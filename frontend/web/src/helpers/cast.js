// Casting to a TV with Google's Cast sender, where Chrome has it: unlike the browser's own casting, which hands the TV
// only the video, this hands it the film, its subtitles (switched on, in the size and colour chosen), and where to
// start. The TV then plays it from the NAS itself. Google's script is fetched only when someone casts.
const SDK = "https://www.gstatic.com/cv/js/sender/v1/cast_sender.js?loadCastFramework=1";
let ready = null;

// castAvailable loads the sender once; false where there's no Cast (Safari, Firefox) or it can't be fetched.
function castAvailable() {
  if (ready) return ready;
  ready = new Promise((resolve) => {
    if (!/Chrome\//.test(navigator.userAgent) || /CriOS|Edg\//.test(navigator.userAgent)) return resolve(false);
    const done = (ok) => resolve(!!ok && !!window.cast?.framework);
    window.__onGCastApiAvailable = done;
    const s = document.createElement("script");
    s.src = SDK;
    s.onerror = () => resolve(false);
    document.head.appendChild(s);
    setTimeout(() => resolve(false), 8000);
  });
  return ready;
}

const absolute = (u) => new URL(u, location.href).href;
const CONTENT = { mp4: "video/mp4", m4v: "video/mp4", mov: "video/mp4", webm: "video/webm", mkv: "video/x-matroska" };

// The look of subtitles on the TV: the size and colour chosen in the player.
function trackStyle(size, color) {
  const style = new window.chrome.cast.media.TextTrackStyle();
  style.fontScale = { s: 0.65, m: 0.8, l: 1 }[size] || 0.8;
  style.foregroundColor = color === "yellow" ? "#FFD60AFF" : "#FFFFFFFF";
  style.backgroundColor = "#00000088";
  return style;
}

// castToTV asks which TV, then plays the film there, with every subtitle file it has (tracks: [{ url, lang, name }]),
// the one at active switched on (-1: none). direct, if given, is asked once the TV is picked for a link the TV can
// reach from anywhere ({ url, tracks }, or null to use url). It says "cast", "cancelled", "failed" (the TV couldn't
// play it), or "unavailable" (use another way).
export async function castToTV({ url, name, title, tracks = [], active = -1, start = 0, poster = "", size = "m", color = "white", direct = null }) {
  if (!(await castAvailable())) return "unavailable";
  const { framework } = window.cast;
  const media = window.chrome.cast.media;
  const ctx = framework.CastContext.getInstance();
  ctx.setOptions({ receiverApplicationId: media.DEFAULT_MEDIA_RECEIVER_APP_ID, autoJoinPolicy: window.chrome.cast.AutoJoinPolicy.ORIGIN_SCOPED });
  try {
    await ctx.requestSession();
  } catch {
    return "cancelled";
  }
  const link = direct ? await direct().catch(() => null) : null;
  if (link) ({ url, tracks, active } = link);
  const info = new media.MediaInfo(absolute(url), CONTENT[(name.split(".").pop() || "").toLowerCase()] || "video/mp4");
  info.metadata = new media.MovieMediaMetadata();
  info.metadata.title = title;
  if (poster) info.metadata.images = [new window.chrome.cast.Image(absolute(poster))];
  const request = new media.LoadRequest(info);
  if (tracks.length) {
    info.tracks = tracks.map((t, i) => {
      const track = new media.Track(i + 1, media.TrackType.TEXT);
      track.trackContentId = absolute(t.url);
      track.trackContentType = "text/vtt";
      track.subtype = media.TextTrackType.SUBTITLES;
      track.name = t.name || t.lang;
      track.language = t.lang === "und" ? "" : t.lang;
      return track;
    });
    info.textTrackStyle = trackStyle(size, color);
    request.activeTrackIds = active >= 0 ? [active + 1] : [];
  }
  request.currentTime = start;
  request.autoplay = true;
  try {
    await ctx.getCurrentSession().loadMedia(request);
  } catch {
    ctx.endCurrentSession(true);
    return "failed";
  }
  return "cast";
}

// castControls follows the film on the TV and steers it: play or pause, move to a time, stop casting. onChange hears
// where it is (connected, paused, time, duration, and the TV's name) whenever that changes.
export function castControls(onChange, look = "") {
  const { framework } = window.cast;
  let lastLook = look; // the subtitles' size and colour the film was sent with
  const player = new framework.RemotePlayer();
  const ctl = new framework.RemotePlayerController(player);
  const E = framework.RemotePlayerEventType;
  const events = [E.IS_CONNECTED_CHANGED, E.IS_PAUSED_CHANGED, E.CURRENT_TIME_CHANGED, E.DURATION_CHANGED];
  const fire = () => onChange({
    connected: player.isConnected, paused: player.isPaused, time: player.currentTime, duration: player.duration,
    device: framework.CastContext.getInstance().getCurrentSession()?.getCastDevice()?.friendlyName || "the TV",
  });
  for (const e of events) ctl.addEventListener(e, fire);
  fire();
  return {
    toggle: () => ctl.playOrPause(),
    seek: (t) => { player.currentTime = t; ctl.seek(); },
    stop: () => framework.CastContext.getInstance().endCurrentSession(true),
    // Which subtitles show on the TV (-1: none), and how they look. The TV's player switches subtitles as asked, but
    // many keep the look they started with; so a new size or colour plays the film again, from where it is, in it.
    subtitles: (index, size, color) => {
      const session = framework.CastContext.getInstance().getCurrentSession();
      const ms = session?.getMediaSession();
      if (!ms) return;
      const active = index >= 0 ? [index + 1] : [];
      const look = `${size}|${color}`;
      if (look === lastLook) {
        ms.editTracksInfo(new window.chrome.cast.media.EditTracksInfoRequest(active, trackStyle(size, color)), () => {}, () => {});
        return;
      }
      lastLook = look;
      const info = ms.media;
      info.textTrackStyle = trackStyle(size, color);
      const request = new window.chrome.cast.media.LoadRequest(info);
      request.currentTime = ms.getEstimatedTime();
      request.activeTrackIds = active;
      request.autoplay = player.isPaused !== true;
      session.loadMedia(request).catch(() => {});
    },
    off: () => { for (const e of events) ctl.removeEventListener(e, fire); },
  };
}
