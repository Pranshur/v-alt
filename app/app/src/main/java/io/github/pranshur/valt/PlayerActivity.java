package io.github.pranshur.valt;

import android.animation.ValueAnimator;
import android.app.Activity;
import android.app.PendingIntent;
import android.app.PictureInPictureParams;
import android.content.BroadcastReceiver;
import android.content.Context;
import android.content.Intent;
import android.content.IntentFilter;
import android.content.pm.ActivityInfo;
import android.content.res.Configuration;
import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.media.AudioAttributes;
import android.media.AudioFocusRequest;
import android.media.AudioManager;
import android.media.MediaMetadata;
import android.media.session.MediaSession;
import android.media.session.PlaybackState;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.util.Log;
import android.util.LruCache;
import android.util.Rational;
import android.util.TypedValue;
import android.view.Gravity;
import android.view.MotionEvent;
import android.view.ScaleGestureDetector;
import android.view.View;
import android.view.ViewConfiguration;
import android.view.ViewGroup;
import android.view.WindowInsets;
import android.view.WindowInsetsController;
import android.view.WindowManager;
import android.view.animation.LinearInterpolator;
import android.widget.FrameLayout;
import android.widget.ImageButton;
import android.widget.ImageView;
import android.widget.LinearLayout;
import android.widget.ProgressBar;
import android.widget.ScrollView;
import android.widget.SeekBar;
import android.widget.TextView;
import androidx.mediarouter.media.MediaRouter;
import com.google.android.gms.cast.CastDevice;
import com.google.android.gms.cast.MediaInfo;
import com.google.android.gms.cast.MediaLoadRequestData;
import com.google.android.gms.cast.MediaSeekOptions;
import com.google.android.gms.cast.MediaStatus;
import com.google.android.gms.cast.MediaTrack;
import com.google.android.gms.cast.framework.CastContext;
import com.google.android.gms.cast.framework.CastSession;
import com.google.android.gms.cast.framework.SessionManagerListener;
import com.google.android.gms.cast.framework.media.RemoteMediaClient;
import io.github.pranshur.valt.MainActivity.VaultApi;
import java.net.URLEncoder;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import org.json.JSONArray;
import org.json.JSONObject;
import org.videolan.libvlc.LibVLC;
import org.videolan.libvlc.Media;
import org.videolan.libvlc.MediaPlayer;
import org.videolan.libvlc.RendererDiscoverer;
import org.videolan.libvlc.RendererItem;
import org.videolan.libvlc.interfaces.IMedia;





/**
 * Films and episodes, played by VLC on the phone: any file, straight from the NAS, as it is.
 *
 * Gestures: a tap shows the controls; a double tap either side skips ten seconds, and more taps
 * there keep adding; holding plays at 2×; a sideways drag scrubs, showing the frame it will land on; up and down is
 * brightness on the left and volume on the right; pinching zooms in, and a drag then moves the picture.
 * Casting sends it to a TV (VLC converts it there and then when the TV needs that), the phone being the remote.
 * How far it got goes back to Vault as it plays, for Continue watching; a series goes on to its next episode.
 */
public class PlayerActivity extends Activity {
    private static final String TAG = "valt-player";
    // A film or episode: where it is, its subtitles, and what to call it.
    static final class Item {
        final String url, subtitle, title, detail, path, trick, still;

        Item(JSONObject o) {
            url = o.optString("url");
            trick = o.optString("trick", ""); // a download's scrubbing frames, on the phone
            still = o.optString("still", "");  // an episode's picture, for Up next
            subtitle = o.optString("subtitle", "");
            title = o.optString("title", "");
            detail = o.optString("detail", "");
            path = o.optString("path", "");
        }
    }

    private static final float[] SPEEDS = {0.25f, 0.5f, 0.75f, 1f, 1.25f, 1.5f, 1.75f, 2f};
    private static final MediaPlayer.ScaleType[] FITS = {MediaPlayer.ScaleType.SURFACE_BEST_FIT, MediaPlayer.ScaleType.SURFACE_FILL, MediaPlayer.ScaleType.SURFACE_16_9, MediaPlayer.ScaleType.SURFACE_ORIGINAL};
    private static final String[] FIT_NAMES = {"Fit", "Fill the screen", "Stretch to 16:9", "Original size"};
    private static final long[] DELAYS = {-2000, -1000, -500, -250, 0, 250, 500, 1000, 2000};
    private static final int[] SLEEP = {0, 15, 30, 45, 60, -1}; // minutes; -1 the end of this one

    private LibVLC vlc;
    private MediaPlayer player;
    private final Handler ui = new Handler(Looper.getMainLooper());
    private final ExecutorService net = Executors.newSingleThreadExecutor();
    private final ExecutorService prepare = Executors.newSingleThreadExecutor(); // the long wait for a film to be made ready
    private final LruCache<Integer, Bitmap> frames = new LruCache<>(48);

    private View root, stage, controls, loading, casting, preview, meter, meterFill, sheetScrim, upNext, rippleLeft, rippleRight;
    private TextView title, detail, time, pill, previewTime, previewDelta, castingName, speedNow, next, sheetTitle, upNextIn, upNextTitle, rippleLeftText, rippleRightText;
    private ImageButton playPause, cast, unlock;
    private ImageView previewFrame, meterIcon;
    private SeekBar seek;
    private ProgressBar upNextBar;
    private LinearLayout sheetList;

    private Item current;
    private final ArrayList<Item> queue = new ArrayList<>();
    private String base;
    private double startAt;
    private boolean started, ended, locked, dragging;
    private int fit, delayIndex = 4, sleepIndex;
    private float rate = 1f;
    private long lastReport, length;

    private final List<RendererDiscoverer> discoverers = new ArrayList<>();
    private final List<RendererItem> tvs = new ArrayList<>();
    private RendererItem tv;

    // Google Cast: the TV plays the film from V-alt itself; the phone is then only its remote.
    private CastContext castCtx;
    private MediaRouter router;
    private final List<MediaRouter.RouteInfo> routes = new ArrayList<>();
    private RemoteMediaClient remote;
    private String castName = "";
    private long tvSeen = -1; // seconds since the V-alt TV app last looked in; -1 none
    private boolean offline;

    @Override
    protected void onCreate(Bundle saved) {
        super.onCreate(saved);
        getWindow().addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON);
        // The film fills the whole screen, camera hole and all.
        if (Build.VERSION.SDK_INT >= 30) {
            getWindow().setDecorFitsSystemWindows(false);
            WindowManager.LayoutParams wl = getWindow().getAttributes();
            wl.layoutInDisplayCutoutMode = WindowManager.LayoutParams.LAYOUT_IN_DISPLAY_CUTOUT_MODE_ALWAYS;
            getWindow().setAttributes(wl);
        }
        setContentView(R.layout.player);
        findViewById(R.id.frame).setOnApplyWindowInsetsListener((v, in) -> {
            statusTop = Build.VERSION.SDK_INT >= 30 ? in.getInsets(WindowInsets.Type.statusBars()).top : in.getSystemWindowInsetTop();
            navBottom = Build.VERSION.SDK_INT >= 30 ? in.getInsets(WindowInsets.Type.navigationBars()).bottom : in.getSystemWindowInsetBottom();
            arrange();
            // The film and its controls both use the whole screen, the camera hole showing through (as asked): nothing
            // is pushed in from the edge for it.
            return in;
        });
        immersive();
        find();

        offline = getIntent().getBooleanExtra("offline", false);
        try {
            if (getIntent().getStringExtra("item") == null) {
                // Opened from the cast notification: the remote for what the TV is playing.
                current = castingNow();
                if (current == null) { finish(); return; }
                getIntent().putExtra("queue", "[]");
            } else {
                JSONObject o = new JSONObject(getIntent().getStringExtra("item"));
                current = new Item(o);
                partyId = o.optString("party", "");
                about = o.optJSONObject("about");
                similar = o.optJSONArray("similar");
            }
            JSONArray q = new JSONArray(getIntent().getStringExtra("queue"));
            for (int i = 0; i < q.length(); i++) queue.add(new Item(q.getJSONObject(i)));
        } catch (Exception e) {
            finish();
            return;
        }
        if (current.url.isEmpty()) { finish(); return; }
        base = getIntent().getStringExtra("base");

        ArrayList<String> options = new ArrayList<>();
        // The NAS is a small Pi: a little more buffer at home, and much more from another house, where the film comes over
        // the internet and a moment's slowness otherwise stalls it (and VLC may jump while it recovers).
        String host = Uri.parse(base == null ? "" : base).getHost();
        boolean home = host != null && (host.startsWith("192.168.") || host.startsWith("10.") || host.startsWith("127.") || host.startsWith("172.") || host.endsWith(".local"));
        options.add("--network-caching=" + (home ? 2000 : 8000));
        Log.i(TAG, "[play] buffer " + (home ? "2 s (home)" : "8 s (from afar)"));
        options.add("--audio-time-stretch");   // speech stays natural at other speeds
        vlc = new LibVLC(this, options);
        player = new MediaPlayer(vlc);
        attachVideo(upright());
        player.setEventListener(this::onEvent);
        findTVs();
        boolean fromCast = getIntent().getStringExtra("item") == null;
        startCast(fromCast);
        // Together, it's the one film: nothing plays on by itself (the next episode is offered at the end, for everyone).
        if (!partyId.isEmpty()) { partyQueue.addAll(queue); partyNext = queue.isEmpty() ? null : queue.get(0); queue.clear(); }
        if (!fromCast) { double from = getIntent().getDoubleExtra("start", 0); whenPicture(() -> load(current, from)); }
        if (!partyId.isEmpty()) partyStart();
        wire();
        findViewById(R.id.fit).setOnClickListener(v -> toggleFullscreen());
        arrange();
        mediaSession();
        registerReceiver(noisy, new IntentFilter(AudioManager.ACTION_AUDIO_BECOMING_NOISY));
        listenForPip();
        showControls();
    }

    private void find() {
        root = findViewById(R.id.root);
        stage = findViewById(R.id.stage);
        controls = findViewById(R.id.controls);
        loading = findViewById(R.id.loading);
        casting = findViewById(R.id.casting);
        castingName = findViewById(R.id.castingName);
        preview = findViewById(R.id.preview);
        previewFrame = findViewById(R.id.previewFrame);
        previewTime = findViewById(R.id.previewTime);
        previewDelta = findViewById(R.id.previewDelta);
        meter = findViewById(R.id.meter);
        meterFill = findViewById(R.id.meterFill);
        meterIcon = findViewById(R.id.meterIcon);
        pill = findViewById(R.id.pill);
        title = findViewById(R.id.title);
        detail = findViewById(R.id.detail);
        time = findViewById(R.id.time);
        speedNow = findViewById(R.id.speedNow);
        next = findViewById(R.id.next);
        playPause = findViewById(R.id.playpause);
        cast = findViewById(R.id.cast);
        unlock = findViewById(R.id.unlock);
        seek = findViewById(R.id.seek);
        sheetScrim = findViewById(R.id.sheetScrim);
        sheetTitle = findViewById(R.id.sheetTitle);
        sheetList = findViewById(R.id.sheetList);
        upNext = findViewById(R.id.upNext);
        upNextIn = findViewById(R.id.upNextIn);
        upNextTitle = findViewById(R.id.upNextTitle);
        upNextBar = findViewById(R.id.upNextBar);
        rippleLeft = findViewById(R.id.rippleLeft);
        rippleRight = findViewById(R.id.rippleRight);
        rippleLeftText = findViewById(R.id.rippleLeftText);
        rippleRightText = findViewById(R.id.rippleRightText);
    }

    private void wire() {
        findViewById(R.id.back).setOnClickListener(v -> finish());
        findViewById(R.id.pip).setOnClickListener(v -> pip());
        findViewById(R.id.settings).setOnClickListener(v -> settings());
        findViewById(R.id.cc).setOnClickListener(v -> captions());
        cast.setOnClickListener(v -> castSheet());
        playPause.setOnClickListener(v -> { toggle(); showControls(); });
        findViewById(R.id.rewind).setOnClickListener(v -> { skip(-10); showControls(); });
        findViewById(R.id.forward).setOnClickListener(v -> { skip(10); showControls(); });
        findViewById(R.id.lock).setOnClickListener(v -> lock(true));
        unlock.setOnClickListener(v -> lock(false));
        next.setOnClickListener(v -> playNext());
        speedNow.setOnClickListener(v -> speeds());
        findViewById(R.id.upNextPlay).setOnClickListener(v -> playNext());
        findViewById(R.id.upNextCancel).setOnClickListener(v -> { stopUpNext(); showControls(); });
        sheetScrim.setOnClickListener(v -> closeSheet());
        seek.setOnSeekBarChangeListener(new SeekBar.OnSeekBarChangeListener() {
            @Override public void onProgressChanged(SeekBar s, int v, boolean user) { if (user) showPreview(v * 1000L, now()); }
            @Override public void onStartTrackingTouch(SeekBar s) { dragging = true; ui.removeCallbacks(hide); }
            @Override public void onStopTrackingTouch(SeekBar s) {
                dragging = false;
                endScrub();
                seekTo(s.getProgress() * 1000L);
                showControls();
            }
        });
        gestures();
    }

    // ---- Playing ----

    private void load(Item it, double from) {
        Log.i(TAG, "[play] " + it.path + (from > 0 ? " from " + clock((long) (from * 1000)) : ""));
        ui.removeCallbacks(pictureCheck);
        vouts = 0;
        if (!it.path.equals(noPictureFor)) { noPictureFor = it.path; noPicture = 0; }
        current = it;
        started = false;
        ended = false;
        startAt = from;
        title.setText(it.title);
        if (session != null) session.setMetadata(new MediaMetadata.Builder().putString(MediaMetadata.METADATA_KEY_TITLE, it.title).putString(MediaMetadata.METADATA_KEY_ARTIST, it.detail).build());
        detail.setText(it.detail);
        detail.setVisibility(it.detail.isEmpty() || upright() ? View.GONE : View.VISIBLE);
        next.setVisibility(queue.isEmpty() || upright() ? View.GONE : View.VISIBLE);
        loading.setVisibility(View.VISIBLE);
        frames.evictAll();
        if (!it.path.equals(trickFor) || trickSheets == null) loadTrick(it);
        if (below != null) fillBelow();
        Media media = new Media(vlc, Uri.parse(it.url));
        media.setHWDecoderEnabled(true, false);
        player.setMedia(media);
        media.release();
        if (!it.subtitle.isEmpty()) player.addSlave(IMedia.Slave.Type.Subtitle, Uri.parse(it.subtitle), true);
        player.play();
        player.setRate(rate);
    }

    private void onEvent(MediaPlayer.Event e) {
        switch (e.type) {
            case MediaPlayer.Event.Playing:
                retries = 0;
                holdAudio();
                pipState(true);
                session.setPlaybackState(new PlaybackState.Builder().setActions(SESSION_ACTIONS).setState(PlaybackState.STATE_PLAYING, player.getTime(), rate).build());
                loading.setVisibility(View.GONE);
                playPause.setImageResource(R.drawable.ic_pause);
                if (!started) {
                    started = true;
                    ui.postDelayed(pictureCheck, 4000);
                    ui.postDelayed(this::autoSubtitles, 800);
                    ui.postDelayed(this::autoSubtitles, 3000);
                    if (startAt > 5) player.setTime((long) (startAt * 1000));
                    player.setRate(rate);
                    player.setSpuDelay(DELAYS[delayIndex] * 1000);
                }
                break;
            case MediaPlayer.Event.Vout:
                vouts = e.getVoutCount();
                Log.i(TAG, "[play] drawing the picture in " + vouts + " place(s)");
                break;
            case MediaPlayer.Event.Paused:
                pipState(false);
                session.setPlaybackState(new PlaybackState.Builder().setActions(SESSION_ACTIONS).setState(PlaybackState.STATE_PAUSED, player.getTime(), 0).build());
                playPause.setImageResource(R.drawable.ic_play);
                report(true);
                showControls();
                break;
            case MediaPlayer.Event.Buffering:
                loading.setVisibility(e.getBuffering() < 100f && started ? View.VISIBLE : View.GONE);
                if (!partyId.isEmpty()) partyBuffering(e.getBuffering() < 100f && started);
                break;
            case MediaPlayer.Event.LengthChanged:
                length = e.getLengthChanged();
                seek.setMax((int) (length / 1000));
                break;
            case MediaPlayer.Event.TimeChanged:
                lastTime = e.getTimeChanged();
                if (!dragging) {
                    seek.setProgress((int) (e.getTimeChanged() / 1000));
                    time.setText(clock(e.getTimeChanged()) + "  /  " + clock(length));
                }
                report(false);
                break;
            case MediaPlayer.Event.EndReached:
                Log.i(TAG, "[play] ended: " + current.path + (queue.isEmpty() ? "" : ", next of " + queue.size()));
                ended = true;
                report(true);
                if (partyOn) { partyEndShow(); break; }
                if (SLEEP[sleepIndex] == -1) { sleepIndex = 0; finish(); return; }
                if (queue.isEmpty()) finish();
                else startUpNext();
                break;
            case MediaPlayer.Event.EncounteredError:
                // The Wi-Fi blinked, or the NAS was busy: tried again from where it was, a few times, before giving up.
                Log.w(TAG, "[play] error at " + clock(lastTime) + " in " + current.path + ", try " + (retries + 1));
                if (started && retries < 3) {
                    retries++;
                    long at = lastTime;
                    flash(null, "Reconnecting…");
                    ui.postDelayed(() -> load(current, at / 1000.0), 1500L * retries);
                    break;
                }
                loading.setVisibility(View.GONE);
                if (partyOn && !started) { partyTell("failed", 0); break; }
                flash(null, "This file couldn't be played");
                break;
        }
    }

    // How far it got, to Vault: every ten seconds while playing, and on pause, leaving and the end.
    private void report(boolean now) {
        long t = System.currentTimeMillis();
        if (!now && t - lastReport < 10000) return;
        lastReport = t;
        if (length <= 0 || current == null || current.path.isEmpty()) return;
        double pos = ended ? length / 1000.0 : now() / 1000.0;
        // Kept on the phone and given to V-alt straight away, or once it can be reached again: watching a download
        // on a plane still moves Continue watching on.
        Downloads.played(this, base, current.path, pos, length / 1000.0);
    }

    // ---- Being a good citizen of the phone ----

    private static final long SESSION_ACTIONS = PlaybackState.ACTION_PLAY | PlaybackState.ACTION_PAUSE | PlaybackState.ACTION_PLAY_PAUSE
            | PlaybackState.ACTION_SEEK_TO | PlaybackState.ACTION_FAST_FORWARD | PlaybackState.ACTION_REWIND | PlaybackState.ACTION_SKIP_TO_NEXT;
    private MediaSession session;
    private AudioFocusRequest focus;
    private boolean pausedForFocus;
    private int retries;
    private long lastTime;

    // Headset and car buttons, and the phone's own media controls, drive the player.
    private void mediaSession() {
        session = new MediaSession(this, "V-alt");
        session.setCallback(new MediaSession.Callback() {
            @Override public void onPlay() { if (!player.isPlaying()) toggle(); }
            @Override public void onPause() { if (player.isPlaying()) toggle(); }
            @Override public void onSeekTo(long pos) { seekTo(pos); }
            @Override public void onFastForward() { skip(10); }
            @Override public void onRewind() { skip(-10); }
            @Override public void onSkipToNext() { playNext(); }
        });
        session.setMetadata(new MediaMetadata.Builder().putString(MediaMetadata.METADATA_KEY_TITLE, current.title)
                .putString(MediaMetadata.METADATA_KEY_ARTIST, current.detail).build());
        session.setActive(true);
    }

    // The sound is the player's while it plays: a call or another app takes it, and gives it back.
    private void holdAudio() {
        AudioManager audio = (AudioManager) getSystemService(AUDIO_SERVICE);
        if (focus == null) {
            focus = new AudioFocusRequest.Builder(AudioManager.AUDIOFOCUS_GAIN)
                    .setAudioAttributes(new AudioAttributes.Builder().setUsage(AudioAttributes.USAGE_MEDIA).setContentType(AudioAttributes.CONTENT_TYPE_MOVIE).build())
                    .setOnAudioFocusChangeListener(change -> {
                        if (change == AudioManager.AUDIOFOCUS_LOSS || change == AudioManager.AUDIOFOCUS_LOSS_TRANSIENT) {
                            if (player.isPlaying()) {
                                pausedForFocus = change == AudioManager.AUDIOFOCUS_LOSS_TRANSIENT;
                                player.pause();
                            }
                        } else if (change == AudioManager.AUDIOFOCUS_GAIN && pausedForFocus) {
                            pausedForFocus = false;
                            player.play();
                        }
                    }).build();
        }
        audio.requestAudioFocus(focus);
    }

    // Headphones or Bluetooth come out: the film pauses rather than playing out loud.
    private final BroadcastReceiver noisy = new BroadcastReceiver() {
        @Override public void onReceive(Context c, Intent i) {
            if (player != null && player.isPlaying()) player.pause();
        }
    };

    // Where it is now, on the phone or the TV.
    private long now() {
        return remote != null ? remote.getApproximateStreamPosition() : player.getTime();
    }

    // The picture-in-picture play/pause button's message: only from this app (Android 13 lets that be said).
    @android.annotation.SuppressLint("UnspecifiedRegisterReceiverFlag")
    private void listenForPip() {
        if (Build.VERSION.SDK_INT >= 33) registerReceiver(pipToggle, new IntentFilter(PIP_TOGGLE), RECEIVER_NOT_EXPORTED);
        else registerReceiver(pipToggle, new IntentFilter(PIP_TOGGLE));
    }

    // The older way of opening a picture for reading parts of it, on Android before 12.
    @SuppressWarnings("deprecation")
    private static android.graphics.BitmapRegionDecoder regionDecoder(byte[] b) throws java.io.IOException {
        if (Build.VERSION.SDK_INT >= 31) return android.graphics.BitmapRegionDecoder.newInstance(b, 0, b.length);
        return android.graphics.BitmapRegionDecoder.newInstance(b, 0, b.length, false);
    }

    private void toggle() {
        if (remote != null) { remote.togglePlayback(); return; }
        if (player.isPlaying()) { player.pause(); partyTell("pause", player.getTime()); }
        else {
            if (ended) { player.setTime(0); ended = false; }
            player.play();
            partyTell("play", player.getTime());
        }
    }

    private void seekTo(long ms) {
        if (remote != null) {
            remote.seek(new MediaSeekOptions.Builder().setPosition(Math.max(0, ms)).build());
            return;
        }
        long to = Math.max(0, length > 0 ? Math.min(ms, length - 1000) : ms);
        player.setTime(to);
        partyTell("seek", to);
    }

    // ---- Watch together ----
    // A party (the NAS keeps it): this player keeps a live stream open to the NAS and hears every change the moment it
    // happens (an older NAS: asks and is answered at the next change), then plays, pauses or moves to where the party is.
    // Its own presses go to the NAS for everyone. It keeps in step on the NAS's clock (set against it by several quick
    // asks, the quickest kept), quietly a touch faster or slower when a little off, and jumps when well off. Everything
    // anyone does is in the party's log (Up on a paused TV, Menu, or the faces on a phone); what matters flashes up.
    // Leaving the app without saying so drops this person (the others carry on, and they can rejoin from home); Back
    // asks before leaving the party.
    private String partyId = "", partyMe = "", partyDev = "";
    private JSONObject party;
    private long partyVer, partyStall, partyWaited, partyClockAt, partyClockBase;
    private volatile long partySkew;
    private long partyCaught; // when this device last jumped to catch up with the party
    private boolean partyLoaded, partyMuted, partyLeaving; // loaded at the start; kept silent while loading; Leave chosen
    private volatile boolean partyOn, partyVisible = true, partyLongPoll;
    private volatile java.net.HttpURLConnection partyConn;
    private boolean partyApplying;
    private float partyRate = 1f;
    private Item partyNext; // the next episode, for Next episode together (the party's, or this device's queue)
    private final List<Item> partyQueue = new ArrayList<>();
    private TextView partyCount, partyPill, partyButton;
    private String partyAct;
    private LinearLayout partyBoard, partyFaces;
    private FrameLayout partyPanel; // over everything: the log, the leave question, or the end
    private int partyPanelKind;     // 0 none, 1 the log, 2 leaving, 3 the end
    private final java.util.Set<String> partySeen = new java.util.HashSet<>();
    private final Runnable partyTick = this::partySync;
    private final Runnable partyPillHide = () -> { if (partyPill != null) partyPill.animate().alpha(0f).setDuration(250).withEndAction(() -> partyPill.setVisibility(View.GONE)).start(); };

    private void partyStart() {
        partyOn = true;
        android.content.SharedPreferences prefs = getSharedPreferences("valt", MODE_PRIVATE);
        partyDev = prefs.getString("dev", "");
        if (partyDev.isEmpty()) { partyDev = java.util.UUID.randomUUID().toString().substring(0, 12); prefs.edit().putString("dev", partyDev).apply(); }
        Log.i(TAG, "[party] following " + partyId + " on " + partyDev);
        FrameLayout frame = findViewById(R.id.frame);
        partyCount = new TextView(this);
        partyCount.setTextColor(0xFFFFFFFF);
        partyCount.setTextSize(TypedValue.COMPLEX_UNIT_DIP, 140);
        partyCount.setTypeface(android.graphics.Typeface.DEFAULT_BOLD);
        partyCount.setShadowLayer(40, 0, 12, 0x99000000);
        partyCount.setGravity(Gravity.CENTER);
        partyCount.setVisibility(View.GONE);
        frame.addView(partyCount, new FrameLayout.LayoutParams(FrameLayout.LayoutParams.MATCH_PARENT, FrameLayout.LayoutParams.MATCH_PARENT));
        partyBoard = new LinearLayout(this);
        partyBoard.setOrientation(LinearLayout.VERTICAL);
        partyBoard.setPadding(dp(28), dp(22), dp(28), dp(22));
        partyBoard.setBackground(partyRound(0xB3141418, 22));
        partyBoard.setVisibility(View.GONE);
        frame.addView(partyBoard, new FrameLayout.LayoutParams(dp(tvHere ? 420 : 300), FrameLayout.LayoutParams.WRAP_CONTENT, Gravity.CENTER));
        partyButton = new TextView(this);
        partyButton.setTextColor(0xFF000000);
        partyButton.setTextSize(TypedValue.COMPLEX_UNIT_DIP, tvHere ? 18 : 15);
        partyButton.setTypeface(android.graphics.Typeface.DEFAULT_BOLD);
        partyButton.setPadding(dp(22), dp(11), dp(22), dp(11));
        partyButton.setBackground(partyRound(0xFFFFFFFF, 999));
        partyButton.setVisibility(View.GONE);
        partyButton.setOnClickListener(v -> partyPress());
        FrameLayout.LayoutParams bl = new FrameLayout.LayoutParams(FrameLayout.LayoutParams.WRAP_CONTENT, FrameLayout.LayoutParams.WRAP_CONTENT, Gravity.CENTER_HORIZONTAL | Gravity.BOTTOM);
        bl.bottomMargin = dp(tvHere ? 70 : 110);
        frame.addView(partyButton, bl);
        partyPill = new TextView(this);
        partyPill.setTextColor(0xFFFFFFFF);
        partyPill.setTextSize(TypedValue.COMPLEX_UNIT_DIP, 15);
        partyPill.setPadding(dp(10), dp(7), dp(16), dp(7));
        partyPill.setCompoundDrawablePadding(dp(9));
        partyPill.setBackground(partyRound(0xA6141418, 999));
        partyPill.setVisibility(View.GONE);
        partyPill.setOnClickListener(v -> partyLogShow());
        FrameLayout.LayoutParams pl = new FrameLayout.LayoutParams(FrameLayout.LayoutParams.WRAP_CONTENT, FrameLayout.LayoutParams.WRAP_CONTENT, Gravity.TOP | Gravity.END);
        pl.setMargins(0, dp(22), dp(24), 0);
        frame.addView(partyPill, pl);
        partyFaces = new LinearLayout(this);
        partyFaces.setGravity(Gravity.CENTER_VERTICAL);
        partyFaces.setPadding(dp(8), dp(6), dp(12), dp(6));
        partyFaces.setBackground(partyRound(0x8C141418, 999));
        partyFaces.setVisibility(View.GONE);
        partyFaces.setOnClickListener(v -> partyLogShow());
        FrameLayout.LayoutParams fl = new FrameLayout.LayoutParams(FrameLayout.LayoutParams.WRAP_CONTENT, FrameLayout.LayoutParams.WRAP_CONTENT, Gravity.BOTTOM | Gravity.START);
        fl.setMargins(dp(24), 0, 0, dp(tvHere ? 24 : 96));
        frame.addView(partyFaces, fl);
        partyPanel = new FrameLayout(this);
        partyPanel.setVisibility(View.GONE);
        partyPanel.setClickable(true);
        partyPanel.setOnClickListener(v -> { if (partyPanelKind == 1) partyPanelHide(); });
        frame.addView(partyPanel, new FrameLayout.LayoutParams(FrameLayout.LayoutParams.MATCH_PARENT, FrameLayout.LayoutParams.MATCH_PARENT));
        new Thread(this::partyListen, "party").start();
        net.execute(this::partyClock);
        partyTell("ready", 0);
        ui.postDelayed(partyTick, 1000);
        ui.postDelayed(partyHealth, 3000);
    }

    /** The live stream from the NAS: what this person sees, again at every change. Closed while the app is away (so
     *  the NAS counts them as gone after a while), opened again when it's back. An older NAS: asked and answered. */
    private void partyListen() {
        int fails = 0;
        while (partyOn) {
            try {
                if (!partyVisible) { Thread.sleep(500); continue; }
                if (partyLongPoll) {
                    JSONObject d = new JSONObject(VaultApi.get(base + "api/party?since=" + partyVer, 6000, 35000));
                    fails = 0;
                    ui.post(() -> partyApply(d));
                    long v = d.optLong("ver");
                    for (int i = 0; i < 50 && partyOn && partyVer < v; i++) Thread.sleep(20);
                    continue;
                }
                java.net.HttpURLConnection c = VaultApi.open(base + "api/party/events?watch=1&dev=" + partyDev, 6000, 45000);
                partyConn = c;
                int code = c.getResponseCode();
                if (code == 404) { partyLongPoll = true; c.disconnect(); Log.i(TAG, "[party] an older NAS: asking instead"); continue; }
                if (code != 200) throw new java.io.IOException("HTTP " + code);
                java.io.BufferedReader r = new java.io.BufferedReader(new java.io.InputStreamReader(c.getInputStream(), java.nio.charset.StandardCharsets.UTF_8));
                String l;
                while (partyOn && partyVisible && (l = r.readLine()) != null) {
                    if (!l.startsWith("data: ")) continue;
                    JSONObject d = new JSONObject(l.substring(6));
                    fails = 0;
                    ui.post(() -> partyApply(d));
                }
                c.disconnect();
            } catch (InterruptedException ie) {
                return;
            } catch (Exception e) {
                if (!partyOn) return;
                if (!partyVisible) continue;
                fails++;
                Log.i(TAG, "[party] not reachable (" + fails + "): " + e);
                try { Thread.sleep(Math.min(10000, 1000L * fails)); } catch (InterruptedException ie) { return; }
            }
        }
    }

    /** Sets this device's clock against the NAS's: five quick asks, the quickest kept (half its time each way). */
    private void partyClock() {
        long best = Long.MAX_VALUE, skew = 0;
        for (int i = 0; i < 5 && partyOn; i++) {
            try {
                long t0 = System.currentTimeMillis();
                long n = new JSONObject(VaultApi.get(base + "api/party/time", 4000, 4000)).optLong("now");
                long t1 = System.currentTimeMillis();
                if (n > 0 && t1 - t0 < best) { best = t1 - t0; skew = n - (t0 + t1) / 2; }
            } catch (Exception e) {
                if (e instanceof VaultApi.Refused) return; // an older NAS: its answers' time does
            }
        }
        if (best == Long.MAX_VALUE) return;
        partySkew = skew;
        partyClockAt = android.os.SystemClock.elapsedRealtime();
        partyClockBase = System.currentTimeMillis() - partyClockAt;
        Log.i(TAG, "[party] clock set: " + skew + " ms off the NAS (" + best + " ms there and back)");
    }

    private static JSONObject partyPerson(JSONObject p, String id) {
        org.json.JSONArray ppl = p == null ? null : p.optJSONArray("people");
        for (int k = 0; ppl != null && k < ppl.length(); k++) {
            JSONObject x = ppl.optJSONObject(k);
            if (x != null && id.equals(x.optString("id"))) return x;
        }
        return null;
    }

    private void partyApply(JSONObject d) {
        if (!partyOn) return;
        partyVer = d.optLong("ver");
        if (partyClockAt == 0) partySkew = d.optLong("now") - System.currentTimeMillis();
        partyMe = d.optString("me");
        if (!d.optString("beat").isEmpty()) partyFlash(d.optString("beat") + " pressed just before you", d.optString("beat"));
        JSONObject p = d.optJSONObject("party");
        if (p == null || !partyId.equals(p.optString("id"))) {
            JSONObject over = d.optJSONObject("over");
            String why = over != null && partyId.equals(over.optString("id")) ? over.optString("why") : "";
            partyOff(why.equals("film gone") ? "The film was moved or deleted" : why.equals("drive lost") ? "The NAS's drive didn't come back" : "Watching on your own now");
            return;
        }
        // Joined on another device: that one watches now.
        JSONObject mine = partyPerson(p, partyMe);
        String dev = mine == null ? "" : mine.optString("dev");
        if (!dev.isEmpty() && !dev.equals(partyDev)) {
            if (player != null && player.isPlaying()) player.pause();
            partyOff("Watching on your other device now");
            return;
        }
        // The next film together: everyone loads it.
        String path = p.optString("path");
        if (!path.isEmpty() && current != null && !path.equals(current.path)) {
            Item it = partyNext != null && partyNext.path.equals(path) ? partyNext : partyItem(path, p.optString("title"));
            partyNext = null;
            partyLoaded = false;
            partyMoved = false;
            partyLoadingSince = 0;
            partyPanelHide();
            Log.i(TAG, "[party] next together: " + path);
            load(it, 0);
        }
        party = p;
        // The next episode, as the party has it (whoever started it): this device's own copy if it has one (with subtitles).
        JSONObject nx = p.optJSONObject("next");
        if (nx != null && (partyNext == null || !partyNext.path.equals(nx.optString("path")))) {
            Item mineToo = null;
            for (Item q : partyQueue) if (q.path.equals(nx.optString("path"))) mineToo = q;
            partyNext = mineToo != null ? mineToo : partyItem(nx.optString("path"), nx.optString("title"));
        }
        partyNews(p);
        partyFacesFill();
        if (partyPanelKind == 1) partyLogFill();
        partySync();
    }

    /** A film from the library by its path, as the player plays one. */
    private Item partyItem(String path, String title) {
        try {
            return new Item(new JSONObject().put("url", base + "api/file?path=" + URLEncoder.encode(path, "UTF-8").replace("+", "%20")).put("title", title).put("path", path));
        } catch (Exception e) {
            return current;
        }
    }

    /** Stops following the party, saying why: from here it plays on its own. */
    private void partyOff(String why) {
        partyOn = false;
        party = null;
        ui.removeCallbacks(partyTick);
        for (View v : new View[]{partyCount, partyBoard, partyButton, partyFaces, partySlow}) if (v != null) v.setVisibility(View.GONE);
        if (partyPanelKind != 3) partyPanelHide();
        if (player != null && partyRate != 1f) { player.setRate(1f); partyRate = 1f; }
        java.net.HttpURLConnection c = partyConn;
        if (c != null) net.execute(c::disconnect);
        flash(null, why);
        Log.i(TAG, "[party] over: " + why);
    }

    /** What happened since the last look, flashed up: someone else's press, a drop, a wait. Nothing on the first look. */
    private void partyNews(JSONObject p) {
        org.json.JSONArray log = p.optJSONArray("log");
        if (log == null) return;
        boolean first = partySeen.isEmpty();
        for (int k = 0; k < log.length(); k++) {
            JSONObject e = log.optJSONObject(k);
            if (e == null) continue;
            String key = e.optLong("at") + e.optString("did") + e.optString("id");
            if (!partySeen.add(key) || first) continue;
            String did = e.optString("did");
            if (e.optString("id").equals(partyMe) || !PartySync.flashes(did)) continue;
            partyFlash(PartySync.line(did, e.optString("who"), e.optString("note"), false), e.optString("who"));
        }
    }

    /** The pill at the top right, for 4 s, with who it was (and, on a paused TV, how to open the log). */
    private void partyFlash(String text, String who) {
        if (partyPill == null) return;
        boolean paused = party != null && party.optString("state").equals("paused");
        partyPill.setText(tvHere && paused ? text + "  ·  ▲ log" : text);
        partyPill.setCompoundDrawablesRelativeWithIntrinsicBounds(who == null || who.isEmpty() ? null : partyFace(who, 22, false), null, null, null);
        partyPill.animate().cancel();
        partyPill.setAlpha(1f);
        partyPill.setVisibility(View.VISIBLE);
        partyPill.removeCallbacks(partyPillHide);
        partyPill.postDelayed(partyPillHide, 4000);
    }

    /** Someone's round face: their first letter on their colour (the same on every device), a red dot if dropped. */
    private android.graphics.drawable.Drawable partyFace(String name, int sizeDp, boolean dropped) {
        int px = dp(sizeDp);
        Bitmap b = Bitmap.createBitmap(px, px, Bitmap.Config.ARGB_8888);
        android.graphics.Canvas c = new android.graphics.Canvas(b);
        int h = 0;
        for (int i = 0; i < name.length(); i++) h = (h * 31 + name.charAt(i)) % 360;
        android.graphics.Paint pt = new android.graphics.Paint(android.graphics.Paint.ANTI_ALIAS_FLAG);
        pt.setShader(new android.graphics.LinearGradient(0, 0, px, px, partyHsl(h, .75f, .62f), partyHsl((h + 30) % 360, .55f, .38f), android.graphics.Shader.TileMode.CLAMP));
        if (dropped) pt.setAlpha(110);
        c.drawCircle(px / 2f, px / 2f, px / 2f, pt);
        android.graphics.Paint tx = new android.graphics.Paint(android.graphics.Paint.ANTI_ALIAS_FLAG);
        tx.setColor(0xFFFFFFFF);
        tx.setTextSize(px * 0.46f);
        tx.setTypeface(android.graphics.Typeface.DEFAULT_BOLD);
        tx.setTextAlign(android.graphics.Paint.Align.CENTER);
        String letter = name.isEmpty() ? "?" : name.substring(0, 1).toUpperCase(Locale.ROOT);
        c.drawText(letter, px / 2f, px / 2f - (tx.descent() + tx.ascent()) / 2, tx);
        if (dropped) {
            android.graphics.Paint dot = new android.graphics.Paint(android.graphics.Paint.ANTI_ALIAS_FLAG);
            dot.setColor(0xFFFF453A);
            c.drawCircle(px * 0.82f, px * 0.82f, px * 0.17f, dot);
        }
        android.graphics.drawable.BitmapDrawable d = new android.graphics.drawable.BitmapDrawable(getResources(), b);
        d.setBounds(0, 0, px, px);
        return d;
    }

    private static int partyHsl(float h, float s, float l) {
        float c = (1 - Math.abs(2 * l - 1)) * s, x = c * (1 - Math.abs((h / 60f) % 2 - 1)), m = l - c / 2;
        float r, g, b;
        if (h < 60) { r = c; g = x; b = 0; } else if (h < 120) { r = x; g = c; b = 0; } else if (h < 180) { r = 0; g = c; b = x; }
        else if (h < 240) { r = 0; g = x; b = c; } else if (h < 300) { r = x; g = 0; b = c; } else { r = c; g = 0; b = x; }
        return 0xFF000000 | Math.round((r + m) * 255) << 16 | Math.round((g + m) * 255) << 8 | Math.round((b + m) * 255);
    }

    private android.graphics.drawable.GradientDrawable partyRound(int color, int radiusDp) {
        android.graphics.drawable.GradientDrawable g = new android.graphics.drawable.GradientDrawable();
        g.setColor(color);
        g.setCornerRadius(dp(radiusDp));
        if ((color >>> 24) < 0xF0) g.setStroke(Math.max(1, dp(0.5f)), 0x1FFFFFFF);
        return g;
    }

    /** The faces of everyone in, at the bottom left: shown with the controls, in the countdown, and while anyone's
     *  dropped (a red dot on them). Tapped on a phone: the log. */
    private void partyFacesFill() {
        if (partyFaces == null || party == null) return;
        partyFaces.removeAllViews();
        org.json.JSONArray ppl = party.optJSONArray("people");
        boolean dropped = false;
        for (int k = 0; ppl != null && k < ppl.length(); k++) {
            JSONObject x = ppl.optJSONObject(k);
            if (x == null || !x.optBoolean("in")) continue;
            ImageView face = new ImageView(this);
            face.setImageDrawable(partyFace(x.optString("name"), 26, x.optBoolean("dropped")));
            LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(dp(26), dp(26));
            if (partyFaces.getChildCount() > 0) lp.leftMargin = -dp(5);
            partyFaces.addView(face, lp);
            dropped |= x.optBoolean("dropped");
        }
        TextView t = new TextView(this);
        t.setTextColor(0xD9FFFFFF);
        t.setTextSize(TypedValue.COMPLEX_UNIT_DIP, 13);
        t.setPadding(dp(8), 0, 0, 0);
        boolean counting = party.optString("state").equals("playing") && party.optString("did").equals("started") && System.currentTimeMillis() + partySkew < party.optLong("at");
        t.setText(counting ? "all ready" : dropped ? "can rejoin" : tvHere ? "" : "Log");
        partyFaces.addView(t);
        partyFaces.setVisibility(counting || dropped || controlsShown() ? View.VISIBLE : View.GONE);
    }

    /** Plays, pauses or moves to where the party is: PartySync decides, this carries it out. */
    private void partySync() {
        ui.removeCallbacks(partyTick);
        if (!partyOn || party == null || player == null || remote != null) return;
        PartySync.In in = new PartySync.In();
        in.state = party.optString("state");
        in.did = party.optString("did");
        in.lost = party.optString("lost");
        in.serverNow = System.currentTimeMillis() + partySkew;
        in.at = party.optLong("at");
        in.pos = (long) (party.optDouble("pos") * 1000);
        in.started = started;
        in.playing = player.isPlaying();
        in.time = player.getTime();
        in.loading = loading.getVisibility() == View.VISIBLE;
        in.moved = partyMoved;
        in.loaded = partyLoaded;
        in.muted = partyMuted;
        in.lastCatch = partyCaught;
        in.now = System.currentTimeMillis();
        in.ahead = partyAhead;
        in.rate = partyRate;
        in.loadAt = party.optLong("loadAt");
        in.newParty = in.loadAt > 0;
        if (in.state.equals("loading") && partyLoadingSince == 0) partyLoadingSince = in.now;
        in.loadingSince = partyLoadingSince;
        JSONObject mine = partyPerson(party, partyMe);
        if (mine != null) { in.late = mine.optBoolean("late"); in.behind = mine.optBoolean("behind"); in.failed = mine.optBoolean("failed"); }
        // Who's still loading (for Start without), and whether someone couldn't open the film.
        org.json.JSONArray ppl = party.optJSONArray("people");
        List<String> slow = new ArrayList<>();
        for (int k = 0; ppl != null && k < ppl.length(); k++) {
            JSONObject x = ppl.optJSONObject(k);
            if (x == null || !x.optBoolean("in") || x.optBoolean("dropped") || x.optString("id").equals(partyMe)) continue;
            if (!x.optBoolean("loaded")) slow.add(x.optString("name"));
            in.someoneFailed |= x.optBoolean("failed");
        }
        in.slowNames = slow.size() <= 2 ? String.join(" and ", slow) : slow.get(0) + " and " + (slow.size() - 1) + " more";
        // Who everyone's waiting for (stuck loading), and how far they've got.
        String waitFor = in.did.equals("waiting") ? party.optString("waitFor") : "";
        if (!waitFor.isEmpty()) {
            in.waitMe = waitFor.equals(partyMe);
            JSONObject x = partyPerson(party, waitFor);
            if (x != null) { in.waitName = x.optString("name"); in.waitAhead = x.optDouble("ahead", -1); }
            if (in.waitMe) in.waitAhead = partyAhead;
        }
        partySlowLine(in);
        PartySync.Out o = PartySync.decide(in);
        partyApplying = true;
        try {
            partyBoardFill(o.board);
            if (o.text == null) partyCount.setVisibility(View.GONE);
            else if (!o.big && o.text.contains("\n")) {
                // A title and a smaller line under it.
                int nl = o.text.indexOf('\n');
                android.text.SpannableString sp = new android.text.SpannableString(o.text);
                sp.setSpan(new android.text.style.RelativeSizeSpan(0.6f), nl, o.text.length(), 0);
                sp.setSpan(new android.text.style.ForegroundColorSpan(0xB3EBEBF5), nl, o.text.length(), 0);
                partyCount.setTextSize(TypedValue.COMPLEX_UNIT_DIP, tvHere ? 34 : 26);
                partyCount.setText(sp);
                partyCount.setVisibility(View.VISIBLE);
            } else {
                partyCount.setTextSize(TypedValue.COMPLEX_UNIT_DIP, o.big ? 140 : tvHere ? 34 : 26);
                partyCount.setText(o.text);
                partyCount.setVisibility(View.VISIBLE);
            }
            partyButtonShow(o.button, o.act);
            if (o.volume >= 0) { player.setVolume(o.volume); partyMuted = o.volume == 0; }
            if (!Double.isNaN(o.startAt)) startAt = o.startAt;
            if (!Float.isNaN(o.rate)) {
                player.setRate(o.rate);
                if ((o.rate == 1f) != (partyRate == 1f)) Log.i(TAG, "[party] " + (o.rate == 1f ? "in step" : "nudging at " + o.rate + "x, " + (in.time - in.pos - (in.serverNow - in.at)) + " ms off"));
                partyRate = o.rate;
            }
            if (o.seekTo >= 0) {
                if (o.caught) { partyCaught = in.now; Log.i(TAG, "[party] catching up " + (o.seekTo - in.time) + " ms"); }
                player.setTime(o.seekTo);
            }
            if (o.pause && player.isPlaying()) player.pause();
            if (o.play && !player.isPlaying() && !ended) player.play();
            if (o.moved) partyMoved = true;
            if (o.tell != null) {
                partyLoaded = true;
                Log.i(TAG, "[party] loaded at " + in.time + " ms, " + Math.round(partyAhead) + " s ahead");
                long t = in.time;
                ui.post(() -> partyTell("loaded", t));
            }
            if (!in.state.equals("loading")) partyLoadingSince = 0;
            if (partyFaces.getVisibility() == View.VISIBLE || in.serverNow < in.at) partyFacesFill();
        } finally {
            partyApplying = false;
        }
        ui.postDelayed(partyTick, o.next);
    }

    /** While everyone loads: who's ready and who's still loading, and how far (S4). */
    private void partyBoardFill(boolean show) {
        if (!show) { partyBoard.setVisibility(View.GONE); return; }
        partyBoard.removeAllViews();
        TextView title = new TextView(this);
        title.setText("Getting everyone ready");
        title.setTextColor(0xFFFFFFFF);
        title.setTypeface(android.graphics.Typeface.DEFAULT_BOLD);
        title.setTextSize(TypedValue.COMPLEX_UNIT_DIP, tvHere ? 24 : 19);
        title.setGravity(Gravity.CENTER);
        title.setPadding(0, 0, 0, dp(12));
        partyBoard.addView(title);
        org.json.JSONArray ppl = party.optJSONArray("people");
        for (int k = 0; ppl != null && k < ppl.length(); k++) {
            JSONObject x = ppl.optJSONObject(k);
            if (x == null || !x.optBoolean("in") || x.optBoolean("dropped")) continue;
            boolean me = x.optString("id").equals(partyMe);
            LinearLayout row = new LinearLayout(this);
            row.setGravity(Gravity.CENTER_VERTICAL);
            row.setPadding(0, dp(6), 0, dp(6));
            ImageView face = new ImageView(this);
            face.setImageDrawable(partyFace(x.optString("name"), 26, false));
            row.addView(face, new LinearLayout.LayoutParams(dp(26), dp(26)));
            LinearLayout mid = new LinearLayout(this);
            mid.setOrientation(LinearLayout.VERTICAL);
            mid.setPadding(dp(12), 0, dp(10), 0);
            TextView name = new TextView(this);
            name.setText(me ? "You" : x.optString("name"));
            name.setTextColor(0xFFFFFFFF);
            name.setTextSize(TypedValue.COMPLEX_UNIT_DIP, tvHere ? 17 : 15);
            name.setTypeface(android.graphics.Typeface.DEFAULT_BOLD);
            mid.addView(name);
            double ahead = me ? partyAhead : x.optDouble("ahead", -1);
            boolean ready = x.optBoolean("loaded"), failed = x.optBoolean("failed");
            if (!ready && !failed && ahead >= 0) {
                ProgressBar bar = new ProgressBar(this, null, android.R.attr.progressBarStyleHorizontal);
                bar.setMax(100);
                bar.setProgress((int) Math.min(100, ahead / PartySync.AHEAD * 100));
                bar.setProgressTintList(android.content.res.ColorStateList.valueOf(0xFFFFFFFF));
                bar.setProgressBackgroundTintList(android.content.res.ColorStateList.valueOf(0x33FFFFFF));
                mid.addView(bar, new LinearLayout.LayoutParams(dp(130), dp(6)));
            }
            row.addView(mid, new LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1));
            TextView st = new TextView(this);
            st.setTextSize(TypedValue.COMPLEX_UNIT_DIP, 13);
            st.setPadding(dp(9), dp(3), dp(9), dp(3));
            if (ready) { st.setText("Ready"); st.setTextColor(0xFF30D158); st.setBackground(partyRound(0x2630D158, 6)); }
            else if (failed) { st.setText("Couldn't open it"); st.setTextColor(0xFFFF6961); st.setBackground(partyRound(0x26FF453A, 6)); }
            else { st.setText(ahead >= 0 ? "Loading · " + (int) Math.min(PartySync.AHEAD, Math.floor(ahead)) + " of " + (int) PartySync.AHEAD + " s" : "Loading…"); st.setTextColor(0xCCFFFFFF); st.setBackground(partyRound(0x1FFFFFFF, 6)); }
            row.addView(st);
            partyBoard.addView(row);
        }
        partyBoard.setVisibility(View.VISIBLE);
    }

    /** The one button over the film: Start without, Try again, Catch up. On a TV, OK presses it (Catch up: down,
     *  as OK still pauses while the film plays). */
    private void partyButtonShow(String label, String act) {
        if (label == null) { partyButton.setVisibility(View.GONE); partyAct = null; return; }
        partyAct = act;
        partyButton.setText(tvHere && "catchup".equals(act) ? "▼  " + label : tvHere ? "OK  ·  " + label : label);
        partyButton.setVisibility(View.VISIBLE);
    }

    private void partyPress() {
        if (partyAct == null || player == null) return;
        String act = partyAct;
        Log.i(TAG, "[party] pressed " + act);
        if (act.equals("loading")) {
            // Try again: open the film afresh, where the party is.
            partyLoaded = false;
            partyMoved = false;
            load(current, party == null ? 0 : party.optDouble("pos"));
        }
        if (act.equals("catchup") && party != null) {
            long target = (long) (party.optDouble("pos") * 1000) + (System.currentTimeMillis() + partySkew - party.optLong("at"));
            player.setTime(target + 1500);
            partyCaught = System.currentTimeMillis();
        }
        partyTell(act, player.getTime());
        partyButton.setVisibility(View.GONE);
    }

    private TextView partySlow;

    /** A chip at the top left: watching behind (this device, or someone), or someone's link slower than the film. */
    private void partySlowLine(PartySync.In in) {
        String line = null;
        if (in.behind) line = "Watching " + Math.max(1, (in.pos + (in.serverNow - in.at) - in.time) / 1000) + " s behind the party";
        org.json.JSONArray ppl = party.optJSONArray("people");
        for (int k = 0; ppl != null && k < ppl.length() && line == null; k++) {
            JSONObject x = ppl.optJSONObject(k);
            if (x != null && x.optBoolean("in") && x.optBoolean("behind") && !x.optString("id").equals(partyMe)) line = x.optString("name") + " · watching behind";
        }
        for (int k = 0; ppl != null && k < ppl.length() && line == null; k++) {
            JSONObject x = ppl.optJSONObject(k);
            if (x == null || !x.optBoolean("in") || !x.optBoolean("slow")) continue;
            String route = x.optString("route");
            line = (x.optString("id").equals(partyMe) ? "Slow connection here" : x.optString("name") + " · slow connection")
                    + (route.isEmpty() ? "" : " · " + route);
        }
        if (line == null) { if (partySlow != null) partySlow.setVisibility(View.GONE); return; }
        if (partySlow == null) {
            partySlow = new TextView(this);
            partySlow.setTextColor(0xFFFFFFFF);
            partySlow.setTextSize(TypedValue.COMPLEX_UNIT_DIP, 15);
            partySlow.setPadding(dp(16), dp(8), dp(18), dp(8));
            partySlow.setBackground(partyRound(0x8C1E1E21, 999));
            android.graphics.drawable.GradientDrawable dot = new android.graphics.drawable.GradientDrawable();
            dot.setShape(android.graphics.drawable.GradientDrawable.OVAL);
            dot.setColor(0xFFFFD60A);
            dot.setSize(dp(8), dp(8));
            partySlow.setCompoundDrawablesRelativeWithIntrinsicBounds(dot, null, null, null);
            partySlow.setCompoundDrawablePadding(dp(10));
            FrameLayout.LayoutParams lp = new FrameLayout.LayoutParams(FrameLayout.LayoutParams.WRAP_CONTENT, FrameLayout.LayoutParams.WRAP_CONTENT, Gravity.TOP | Gravity.START);
            lp.setMargins(dp(28), dp(22), 0, 0);
            ((FrameLayout) findViewById(R.id.frame)).addView(partySlow, lp);
        }
        partySlow.setText(line);
        partySlow.setVisibility(View.VISIBLE);
    }

    // ---- The party's panels: the log, leaving, the end ----

    private LinearLayout partyCard(boolean side) {
        partyPanel.removeAllViews();
        partyPanel.setBackgroundColor(side ? 0x59000000 : 0x8C000000);
        LinearLayout card = new LinearLayout(this);
        card.setOrientation(LinearLayout.VERTICAL);
        card.setPadding(dp(22), dp(20), dp(22), dp(20));
        card.setBackground(partyRound(0xF21C1C1F, 18));
        card.setClickable(true);
        return card;
    }

    private TextView partyText(String s, int sp, int color, boolean bold) {
        TextView t = new TextView(this);
        t.setText(s);
        t.setTextSize(TypedValue.COMPLEX_UNIT_DIP, sp);
        t.setTextColor(color);
        if (bold) t.setTypeface(android.graphics.Typeface.DEFAULT_BOLD);
        return t;
    }

    private TextView partyBtn(String label, boolean main, View.OnClickListener go) {
        TextView b = partyText(label, tvHere ? 16 : 15, main ? 0xFF000000 : 0xFFFFFFFF, true);
        b.setPadding(dp(20), dp(10), dp(20), dp(10));
        b.setGravity(Gravity.CENTER);
        b.setBackground(partyRound(main ? 0xFFFFFFFF : 0x2EFFFFFF, 999));
        b.setFocusable(true);
        if (tvHere) b.setForeground(getDrawable(R.drawable.tv_focus));
        b.setOnClickListener(go);
        return b;
    }

    private void partyPanelShow(int kind, View card, FrameLayout.LayoutParams lp) {
        partyPanelKind = kind;
        partyPanel.addView(card, lp);
        partyPanel.setVisibility(View.VISIBLE);
        hideControls();
    }

    private void partyPanelHide() {
        partyPanelKind = 0;
        if (partyPanel != null) { partyPanel.removeAllViews(); partyPanel.setVisibility(View.GONE); }
    }

    /** The party's log: everything anyone did and everything that happened, with when (S7). */
    private void partyLogShow() {
        if (party == null || partyPanel == null) return;
        partyPanelKind = 1;
        partyLogFill();
    }

    private void partyLogFill() {
        LinearLayout card = partyCard(true);
        int in = 0;
        org.json.JSONArray ppl = party.optJSONArray("people");
        for (int k = 0; ppl != null && k < ppl.length(); k++) if (ppl.optJSONObject(k).optBoolean("in")) in++;
        card.addView(partyText("Party · " + in + " in", tvHere ? 20 : 18, 0xFFFFFFFF, true));
        LinearLayout lines = new LinearLayout(this);
        lines.setOrientation(LinearLayout.VERTICAL);
        org.json.JSONArray log = party.optJSONArray("log");
        java.text.SimpleDateFormat hm = new java.text.SimpleDateFormat("HH:mm", Locale.ROOT);
        for (int k = 0; log != null && k < log.length(); k++) {
            JSONObject e = log.optJSONObject(k);
            if (e == null) continue;
            String did = e.optString("did");
            LinearLayout row = new LinearLayout(this);
            row.setPadding(0, dp(7), 0, dp(7));
            row.addView(partyText(hm.format(new java.util.Date(e.optLong("at") - partySkew)), 13, 0x80FFFFFF, false), new LinearLayout.LayoutParams(dp(50), LinearLayout.LayoutParams.WRAP_CONTENT));
            TextView t = partyText(PartySync.line(did, e.optString("who"), e.optString("note"), e.optString("id").equals(partyMe)), 14, 0xFFFFFFFF, false);
            int dot = did.equals("dropped") || did.equals("drive lost") || did.equals("failed") ? 0xFFFF453A : did.equals("waited") || did.equals("waiting") || did.equals("behind") ? 0xFFFFD60A : 0;
            if (dot != 0) {
                android.graphics.drawable.GradientDrawable d = new android.graphics.drawable.GradientDrawable();
                d.setShape(android.graphics.drawable.GradientDrawable.OVAL);
                d.setColor(dot);
                d.setSize(dp(7), dp(7));
                t.setCompoundDrawablesRelativeWithIntrinsicBounds(d, null, null, null);
                t.setCompoundDrawablePadding(dp(7));
            }
            row.addView(t);
            lines.addView(row);
        }
        ScrollView sv = new ScrollView(this);
        sv.addView(lines);
        LinearLayout.LayoutParams sl = new LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, 0, 1);
        sl.topMargin = dp(10);
        card.addView(sv, sl);
        sv.post(() -> sv.fullScroll(View.FOCUS_DOWN));
        if (!tvHere) {
            LinearLayout btns = new LinearLayout(this);
            btns.setPadding(0, dp(12), 0, 0);
            btns.addView(partyBtn("Leave", false, v -> partyLeaveAsk()));
            card.addView(btns);
        }
        FrameLayout.LayoutParams lp;
        if (tvHere) {
            lp = new FrameLayout.LayoutParams(dp(360), FrameLayout.LayoutParams.MATCH_PARENT, Gravity.END);
            lp.setMargins(0, dp(24), dp(24), dp(24));
        } else {
            lp = new FrameLayout.LayoutParams(FrameLayout.LayoutParams.MATCH_PARENT, (int) (getResources().getDisplayMetrics().heightPixels * 0.55), Gravity.BOTTOM);
        }
        partyPanelShow(1, card, lp);
    }

    /** Back in a party: leave it, or stay (S14). */
    private void partyLeaveAsk() {
        LinearLayout card = partyCard(false);
        card.setGravity(Gravity.CENTER_HORIZONTAL);
        card.addView(partyText("Leave the party?", 19, 0xFFFFFFFF, true));
        TextView sub = partyText("The others carry on. You can rejoin from home.", 14, 0xB3FFFFFF, false);
        sub.setGravity(Gravity.CENTER);
        sub.setPadding(0, dp(6), 0, dp(16));
        card.addView(sub);
        LinearLayout btns = new LinearLayout(this);
        TextView stay = partyBtn("Stay", true, v -> partyPanelHide());
        btns.addView(stay);
        View gap = new View(this);
        btns.addView(gap, new LinearLayout.LayoutParams(dp(10), 1));
        btns.addView(partyBtn("Leave", false, v -> { partyLeaving = true; partyLeave(); finish(); }));
        card.addView(btns);
        partyPanelShow(2, card, new FrameLayout.LayoutParams(dp(320), FrameLayout.LayoutParams.WRAP_CONTENT, Gravity.CENTER));
        stay.requestFocus();
    }

    /** The end of the film, together: how long, who, and the next episode together if there is one (S13). */
    private void partyEndShow() {
        LinearLayout card = partyCard(false);
        card.setGravity(Gravity.CENTER_HORIZONTAL);
        long mins = Math.max(1, length / 60000);
        card.addView(partyText("Watched together · " + (mins >= 60 ? mins / 60 + " h " + String.format(Locale.ROOT, "%02d", mins % 60) : mins + " min"), 20, 0xFFFFFFFF, true));
        LinearLayout faces = new LinearLayout(this);
        faces.setGravity(Gravity.CENTER);
        faces.setPadding(0, dp(12), 0, dp(16));
        org.json.JSONArray ppl = party == null ? null : party.optJSONArray("people");
        for (int k = 0; ppl != null && k < ppl.length(); k++) {
            JSONObject x = ppl.optJSONObject(k);
            if (x == null || !x.optBoolean("in")) continue;
            ImageView f = new ImageView(this);
            f.setImageDrawable(partyFace(x.optString("name"), 28, false));
            LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(dp(28), dp(28));
            lp.setMargins(dp(3), 0, dp(3), 0);
            faces.addView(f, lp);
        }
        card.addView(faces);
        LinearLayout btns = new LinearLayout(this);
        TextView first = null;
        if (partyNext != null) {
            Item n = partyNext;
            first = partyBtn("Next episode together", true, v -> {
                try {
                    JSONObject o = new JSONObject().put("id", partyId).put("act", "film").put("path", n.path).put("title", n.title);
                    // And the one after it, if this device knows: so it's offered again at the end.
                    for (int k = 0; k + 1 < partyQueue.size(); k++)
                        if (partyQueue.get(k).path.equals(n.path)) o.put("next", new JSONObject().put("path", partyQueue.get(k + 1).path).put("title", partyQueue.get(k + 1).title));
                    partyTellRaw(o);
                } catch (Exception ignored) { }
                partyPanelHide();
            });
            btns.addView(first);
            View gap = new View(this);
            btns.addView(gap, new LinearLayout.LayoutParams(dp(10), 1));
        }
        TextView done = partyBtn("Done", first == null, v -> partyDone());
        btns.addView(done);
        card.addView(btns);
        partyPanelShow(3, card, new FrameLayout.LayoutParams(FrameLayout.LayoutParams.WRAP_CONTENT, FrameLayout.LayoutParams.WRAP_CONTENT, Gravity.CENTER));
        (first != null ? first : done).requestFocus();
    }

    private void partyDone() {
        partyLeaving = true;
        partyLeave();
        finish();
    }

    // How this device is doing, said to the party every 3 s: bytes loaded ahead (as VLC has them, read but not yet
    // played), how fast the film arrives, and the app. The NAS works out the seconds ahead and whether it keeps up.
    // The clock is set against the NAS's again every minute, and at once if this device's own clock jumps.
    private int lastRead = -1;
    private long lastReadAt;
    private double partyAhead = -1;
    private boolean partyMoved;
    private long partyLoadingSince;
    private final Runnable partyHealth = new Runnable() {
        @Override public void run() {
            if (!partyOn || player == null) return;
            ui.postDelayed(this, 3000);
            long el = android.os.SystemClock.elapsedRealtime();
            if (partyClockAt > 0 && (el - partyClockAt > 60000 || Math.abs(System.currentTimeMillis() - el - partyClockBase) > 1000)) {
                partyClockAt = el; // asked once, not every 3 s while it's being asked
                net.execute(PlayerActivity.this::partyClock);
            }
            org.videolan.libvlc.interfaces.IMedia m = player.getMedia();
            org.videolan.libvlc.interfaces.IMedia.Stats st = m == null ? null : m.getStats();
            if (m != null) m.release();
            if (st == null || party == null) return;
            long now = System.currentTimeMillis();
            int buf = Math.max(0, st.readBytes - st.demuxReadBytes); // int subtraction: right even past 2 GB
            double rate = party.optDouble("rate", 0);
            partyAhead = rate > 0 ? buf * 8 / 1e6 / rate : -1;
            // Speed only while it's still filling (a full cache reads nothing, which isn't a slow link).
            double mbps = 0;
            if (lastRead >= 0 && now > lastReadAt && (partyAhead < 0 || partyAhead < PartySync.AHEAD - 0.5 || loading.getVisibility() == View.VISIBLE))
                mbps = (st.readBytes - lastRead) * 8 / 1e6 / ((now - lastReadAt) / 1000.0);
            lastRead = st.readBytes;
            lastReadAt = now;
            String body = "{\"id\":" + JSONObject.quote(partyId) + ",\"act\":\"health\",\"buf\":" + buf
                    + ",\"mbps\":" + Math.max(0, Math.round(mbps * 100) / 100.0) + ",\"app\":" + JSONObject.quote(BuildConfig.VERSION_NAME) + "}";
            net.execute(() -> {
                try { VaultApi.post(base + "api/party/act", body, 6000, 10000); } catch (Exception ignored) { }
            });
        }
    };

    /** Tells the party what was pressed or happened here. */
    private void partyTell(String act, long ms) {
        if (partyApplying || !partyOn || party == null && !act.equals("ready")) return;
        // Pressed play while the party waits to start: nothing to tell.
        if (party != null && (act.equals("play") || act.equals("pause")) && party.optString("state").equals("playing") && System.currentTimeMillis() + partySkew < party.optLong("at")) return;
        try {
            partyTellRaw(new JSONObject().put("id", partyId).put("act", act).put("pos", Math.max(0, ms) / 1000.0).put("dev", partyDev).put("app", BuildConfig.VERSION_NAME));
        } catch (Exception ignored) { }
    }

    private void partyTellRaw(JSONObject o) {
        String body = o.toString(), act = o.optString("act");
        net.execute(() -> {
            try {
                VaultApi.Answer a = VaultApi.post(base + "api/party/act", body, 6000, 10000);
                if (a.ok()) { JSONObject d = new JSONObject(a.body); ui.post(() -> partyApply(d)); }
                else { Log.w(TAG, "[party] " + act + ": " + a.code); String why = a.why(""); if (!why.isEmpty()) ui.post(() -> flash(null, why)); }
            } catch (Exception e) { Log.w(TAG, "[party] " + act + ": " + e); }
        });
    }

    /** Stuck loading for two seconds while playing: everyone waits until it has enough again (unless it watches
     *  behind, at its own pace). */
    private void partyBuffering(boolean stuck) {
        if (!stuck) { partyStall = 0; return; }
        if (party == null || !party.optString("state").equals("playing")) return;
        JSONObject mine = partyPerson(party, partyMe);
        if (mine != null && mine.optBoolean("behind")) return;
        long t = System.currentTimeMillis();
        if (t - partyCaught < 15000) return; // loading after a catch-up jump isn't a stall to stop everyone for
        if (partyStall == 0) { partyStall = t; ui.postDelayed(() -> partyBuffering(loading.getVisibility() == View.VISIBLE), 2100); return; }
        // Everyone waits until this device has loaded enough again (the NAS says when, from its health); at most every 20 s.
        if (t - partyStall < 2000 || t - partyWaited < 20000) return;
        partyWaited = t;
        Log.i(TAG, "[party] stuck loading: everyone waits (" + Math.round(partyAhead) + " s ahead)");
        partyTell("wait", player.getTime());
    }

    /** Leaves the party on purpose (Leave, or Done at the end). */
    private void partyLeave() {
        if (partyId.isEmpty() || !partyOn) return;
        partyOn = false;
        String body = "{\"id\":" + JSONObject.quote(partyId) + ",\"act\":\"leave\"}", url = base + "api/party/act";
        new Thread(() -> {
            try { VaultApi.post(url, body, 4000, 6000); Log.i(TAG, "[party] left"); } catch (Exception e) { Log.w(TAG, "[party] leaving: " + e); }
        }).start();
    }

    /** The app is going without Leave: the stream closes, and the NAS counts this person as dropped after a while. */
    private void partyQuiet() {
        if (!partyOn) return;
        partyOn = false;
        java.net.HttpURLConnection c = partyConn;
        if (c != null) new Thread(c::disconnect).start();
        Log.i(TAG, "[party] closed without leaving: rejoin from home");
    }

    private void skip(int seconds) {
        seekTo(now() + seconds * 1000L);
    }

    // ---- Next episode ----

    private ValueAnimator countdown;

    private void startUpNext() {
        Item n = queue.get(0);
        upNextTitle.setText(n.title);
        upNext.setVisibility(View.VISIBLE);
        hideControls();
        countdown = ValueAnimator.ofInt(0, 1000).setDuration(8000);
        countdown.setInterpolator(new LinearInterpolator());
        countdown.addUpdateListener(a -> {
            int v = (int) a.getAnimatedValue();
            upNextBar.setProgress(v);
            upNextIn.setText("Up next in " + (int) Math.ceil(8 - v / 125.0));
            if (v >= 1000) playNext();
        });
        countdown.start();
    }

    private void stopUpNext() {
        if (countdown != null) countdown.cancel();
        countdown = null;
        upNext.setVisibility(View.GONE);
    }

    private void playNext() {
        if (queue.isEmpty()) return;
        stopUpNext();
        if (!ended) report(true);
        load(queue.remove(0), 0);
        showControls();
    }

    // ---- Gestures ----

    private final Runnable singleTap = this::tapped;
    private static final int NONE = 0, SEEK = 1, LIGHT = 2, VOLUME = 3, PAN = 4, FAST = 5, PINCH = 6;
    private int gesture = NONE;
    private float downX, downY, startValue, panX, panY;
    private long downAt, startTime, lastTapAt, skipUntil;
    private int lastTapSide, skipSide, skipTotal;
    private float zoom = 1f;
    // Held: 2× until let go.
    private final Runnable longPress = () -> {
        if (gesture != NONE || locked || remote != null) return;
        gesture = FAST;
        player.setRate(2f);
        flash(R.drawable.ic_ff, "2×");
        pill.removeCallbacks(this.hidePill);
    };

    private void gestures() {
        AudioManager audio = (AudioManager) getSystemService(AUDIO_SERVICE);
        int slop = ViewConfiguration.get(this).getScaledTouchSlop() * 2;
        ScaleGestureDetector pinch = new ScaleGestureDetector(this, new ScaleGestureDetector.SimpleOnScaleGestureListener() {
            @Override public boolean onScaleBegin(ScaleGestureDetector d) {
                gesture = PINCH;
                ui.removeCallbacks(longPress);
                return true;
            }

            @Override public boolean onScale(ScaleGestureDetector d) {
                setZoom(zoom * d.getScaleFactor());
                flash(null, zoom <= 1.01f ? "Original" : "Zoom " + Math.round(zoom * 100) + "%");
                return true;
            }
        });
        root.setOnTouchListener((v, e) -> {
            pinch.onTouchEvent(e);
            if (sheetScrim.getVisibility() == View.VISIBLE) return false;
            float w = root.getWidth(), h = root.getHeight();
            switch (e.getActionMasked()) {
                case MotionEvent.ACTION_DOWN:
                    downX = e.getX();
                    downY = e.getY();
                    downAt = System.currentTimeMillis();
                    gesture = NONE;
                    panX = stage.getTranslationX();
                    panY = stage.getTranslationY();
                    ui.postDelayed(longPress, 450);
                    return true;
                case MotionEvent.ACTION_POINTER_DOWN:
                    ui.removeCallbacks(longPress);
                    return true;
                case MotionEvent.ACTION_MOVE: {
                    if (gesture == PINCH || gesture == FAST || locked || e.getPointerCount() > 1) return true;
                    float dx = e.getX() - downX, dy = e.getY() - downY;
                    if (gesture == NONE) {
                        if (Math.abs(dx) < slop && Math.abs(dy) < slop) return true;
                        ui.removeCallbacks(longPress);
                        // Edges belong to the phone's own gestures.
                        if (downY < h * 0.06 || downY > h * 0.94) return true;
                        if (zoom > 1.01f) gesture = PAN;
                        else if (Math.abs(dx) > Math.abs(dy)) {
                            gesture = SEEK;
                            startTime = now();
                            dragging = true;
                        } else if (downX < w / 2) {
                            gesture = LIGHT;
                            float b = getWindow().getAttributes().screenBrightness;
                            startValue = b < 0 ? 0.5f : b;
                        } else {
                            gesture = VOLUME;
                            startValue = audio.getStreamVolume(AudioManager.STREAM_MUSIC) / (float) audio.getStreamMaxVolume(AudioManager.STREAM_MUSIC);
                        }
                    }
                    if (gesture == PAN) {
                        setPan(panX + dx, panY + dy);
                    } else if (gesture == SEEK) {
                        // A full width is a quarter of the film, between one and five minutes.
                        long range = Math.max(60000, Math.min(300000, length / 4));
                        long to = Math.max(0, Math.min(length, startTime + (long) (dx / w * range)));
                        seek.setProgress((int) (to / 1000));
                        showPreview(to, startTime);
                    } else if (gesture == LIGHT || gesture == VOLUME) {
                        float value = Math.max(0f, Math.min(1f, startValue - dy / (h * 0.7f)));
                        if (gesture == LIGHT) {
                            WindowManager.LayoutParams lp = getWindow().getAttributes();
                            lp.screenBrightness = Math.max(0.01f, value);
                            getWindow().setAttributes(lp);
                        } else {
                            int max = audio.getStreamMaxVolume(AudioManager.STREAM_MUSIC);
                            audio.setStreamVolume(AudioManager.STREAM_MUSIC, Math.round(value * max), 0);
                        }
                        showMeter(gesture == LIGHT, value);
                    }
                    return true;
                }
                case MotionEvent.ACTION_UP:
                case MotionEvent.ACTION_CANCEL:
                    ui.removeCallbacks(longPress);
                    if (gesture == FAST) {
                        player.setRate(rate);
                        hidePill.run();
                    } else if (gesture == SEEK) {
                        dragging = false;
                        endScrub();
                        seekTo(seek.getProgress() * 1000L);
                    } else if (gesture == LIGHT || gesture == VOLUME) {
                        meter.postDelayed(() -> meter.setVisibility(View.GONE), 600);
                    } else if (gesture == PINCH) {
                        if (zoom < 1.08f) setZoom(1f);
                    } else if (gesture == NONE && e.getActionMasked() == MotionEvent.ACTION_UP && System.currentTimeMillis() - downAt < 300) {
                        tap(e.getX(), w);
                    }
                    if (e.getActionMasked() == MotionEvent.ACTION_UP) gesture = NONE;
                    return true;
            }
            return true;
        });
    }

    // A tap: on a side, twice quickly, skips; while skipping, each tap there adds ten seconds. Otherwise, after a
    // moment to see that no second tap comes, it shows or hides the controls.
    private void tap(float x, float w) {
        long now = System.currentTimeMillis();
        int side = x < w * 0.4f ? -1 : x > w * 0.6f ? 1 : 0;
        if (locked) { showUnlock(); return; }
        if (side != 0 && now < skipUntil && side == skipSide) {
            ui.removeCallbacks(singleTap);
            skipMore(side);
        } else if (side != 0 && now - lastTapAt < 300 && side == lastTapSide) {
            ui.removeCallbacks(singleTap);
            skipTotal = 0;
            skipMore(side);
        } else {
            ui.removeCallbacks(singleTap);
            ui.postDelayed(singleTap, side == 0 ? 0 : 280);
        }
        lastTapAt = now;
        lastTapSide = side;
    }

    private void tapped() {
        if (controls.getVisibility() == View.VISIBLE && controls.getAlpha() > 0.5f) hideControls();
        else showControls();
    }

    private void skipMore(int side) {
        skipSide = side;
        skipTotal += 10;
        skipUntil = System.currentTimeMillis() + 700;
        skip(side * 10);
        View ripple = side < 0 ? rippleLeft : rippleRight;
        TextView text = side < 0 ? rippleLeftText : rippleRightText;
        ViewGroup.LayoutParams lp = ripple.getLayoutParams();
        lp.width = (int) (root.getWidth() * 0.38f);
        ripple.setLayoutParams(lp);
        text.setText(skipTotal + " seconds");
        ripple.animate().cancel();
        ripple.setAlpha(1f);
        ripple.animate().alpha(0f).setStartDelay(650).setDuration(250).start();
        hideControls();
    }

    // Pinch zoom: the whole picture larger, up to four times, moved by dragging while zoomed.
    private void setZoom(float z) {
        zoom = Math.max(1f, Math.min(4f, z));
        stage.setScaleX(zoom);
        stage.setScaleY(zoom);
        setPan(stage.getTranslationX(), stage.getTranslationY());
    }

    private void setPan(float x, float y) {
        float mx = (zoom - 1) * root.getWidth() / 2, my = (zoom - 1) * root.getHeight() / 2;
        stage.setTranslationX(Math.max(-mx, Math.min(mx, x)));
        stage.setTranslationY(Math.max(-my, Math.min(my, y)));
    }

    private void setFit(int f) {
        fit = f;
        setZoom(1f);
        sizeVideo();
        flash(R.drawable.ic_fullscreen, FIT_NAMES[fit]);
    }

    private void showMeter(boolean light, float value) {
        FrameLayout.LayoutParams lp = (FrameLayout.LayoutParams) meter.getLayoutParams();
        lp.gravity = Gravity.CENTER_VERTICAL | (light ? Gravity.START : Gravity.END);
        meter.setLayoutParams(lp);
        meterIcon.setImageResource(light ? R.drawable.ic_brightness : R.drawable.ic_volume);
        ViewGroup.LayoutParams f = meterFill.getLayoutParams();
        f.height = Math.round(dp(130) * value);
        meterFill.setLayoutParams(f);
        meter.setVisibility(View.VISIBLE);
    }

    // ---- Scrubbing: the frame it will land on, from the NAS ----

    private int wantedFrame = -1;
    private boolean scrubbing;

    // Scrubbing starts: the play and skip buttons and the top bar step aside, so the frame and the bar are all there is.
    private void startScrub() {
        if (scrubbing) return;
        scrubbing = true;
        ui.removeCallbacks(hide);
        for (View v : new View[]{findViewById(R.id.center), findViewById(R.id.topBar)}) v.animate().alpha(0f).setDuration(120).start();
        preview.setAlpha(0f);
        preview.setVisibility(View.VISIBLE);
        preview.animate().alpha(1f).setDuration(120).start();
    }

    private void endScrub() {
        scrubbing = false;
        preview.setVisibility(View.GONE);
        for (View v : new View[]{findViewById(R.id.center), findViewById(R.id.topBar)}) v.animate().alpha(1f).setDuration(160).start();
    }

    private void showPreview(long to, long from) {
        startScrub();
        previewTime.setText(clock(to));
        long d = to - from;
        previewDelta.setText((d >= 0 ? "+" : "−") + clock(Math.abs(d)));
        time.setText(clock(to) + "  /  " + clock(length));
        placePreview(to);
        // From the film's frames on hand: at once, every step of the way.
        Bitmap t = trickFrame(to);
        if (t != null) { previewFrame.setImageBitmap(t); return; }
        int at = (int) (to / 10000) * 10;
        if (at == wantedFrame) return;
        wantedFrame = at;
        Bitmap b = frames.get(at);
        if (b != null) { previewFrame.setImageBitmap(b); return; }
        if (base == null || current.path.isEmpty() || current.url.startsWith("file:")) return;
        String path = current.path;
        net.execute(() -> {
            if (wantedFrame != at) return; // moved on before its turn
            Bitmap got = fetchFrame(path, at);
            if (got == null) return;
            frames.put(at, got);
            ui.post(() -> { if (wantedFrame == at) previewFrame.setImageBitmap(got); });
        });
    }

    // The frame sits just above the bar, over the point it's showing, kept on screen at the ends.
    private void placePreview(long to) {
        if (length <= 0 || root.getWidth() == 0) return;
        android.graphics.Rect r = new android.graphics.Rect();
        seek.getDrawingRect(r);
        ((android.view.ViewGroup) root).offsetDescendantRectToMyCoords(seek, r);
        float track = seek.getWidth() - seek.getPaddingLeft() - seek.getPaddingRight();
        float x = r.left + seek.getPaddingLeft() + track * Math.min(1f, Math.max(0f, to / (float) length));
        int w = preview.getWidth() > 0 ? preview.getWidth() : dp(232), h = preview.getHeight() > 0 ? preview.getHeight() : dp(170);
        float left = Math.max(dp(12), Math.min(root.getWidth() - w - dp(12), x - w / 2f));
        preview.setX(left);
        preview.setY(r.top - h - dp(6));
    }

    // Another film or episode while this one is open (in the corner, say): it takes over, and the place in this one is kept.
    @Override
    protected void onNewIntent(Intent intent) {
        super.onNewIntent(intent);
        String json = intent.getStringExtra("item");
        if (json == null) return; // from the cast notification: the remote is already showing
        try {
            JSONObject o = new JSONObject(json);
            Item it = new Item(o);
            if (it.url.isEmpty()) return;
            if (!ended) report(true);
            stopUpNext();
            setIntent(intent);
            about = o.optJSONObject("about");
            similar = o.optJSONArray("similar");
            showSimilar = false;
            queue.clear();
            JSONArray q = new JSONArray(intent.getStringExtra("queue"));
            for (int i = 0; i < q.length(); i++) queue.add(new Item(q.getJSONObject(i)));
            base = intent.getStringExtra("base");
            offline = intent.getBooleanExtra("offline", false);
            trickFor = "";
            load(it, intent.getDoubleExtra("start", 0));
            if (below != null) below.scrollTo(0, 0);
            showControls();
        } catch (Exception ignored) {
        }
    }

    // ---- Upright: the film in a box at the top, and below it what it is and what's next ----

    private JSONObject about;
    private JSONArray similar;
    private int statusTop, navBottom;
    private boolean showSimilar;
    private int[] topPad;
    private ScrollView below;
    private LinearLayout belowList;
    private final ExecutorService images = Executors.newFixedThreadPool(2);

    private boolean upright() {
        return getResources().getDisplayMetrics().widthPixels < getResources().getDisplayMetrics().heightPixels;
    }

    @Override
    public void onConfigurationChanged(Configuration c) {
        super.onConfigurationChanged(c);
        arrange();
        immersive();
    }

    // Upright: the film in a 16:9 box under the status bar, the panel below it. Sideways: the film, whole screen.
    private void arrange() {
        if (below == null) {
            below = findViewById(R.id.below);
            belowList = findViewById(R.id.belowList);
            fillBelow();
        }
        boolean up = upright() && !isInPictureInPictureMode();
        int w = getResources().getDisplayMetrics().widthPixels;
        FrameLayout.LayoutParams box = (FrameLayout.LayoutParams) root.getLayoutParams();
        box.height = up ? Math.round(w * 9f / 16f) : ViewGroup.LayoutParams.MATCH_PARENT;
        box.topMargin = up ? statusTop : 0;
        root.setLayoutParams(box);
        below.setVisibility(up ? View.VISIBLE : View.GONE);
        below.setPadding(0, up ? statusTop + box.height : 0, 0, up ? navBottom : 0);
        View sheet = findViewById(R.id.sheet);
        ViewGroup.LayoutParams sp = sheet.getLayoutParams();
        sp.width = Math.min(dp(420), w - dp(20));
        sheet.setLayoutParams(sp);
        // In the small box: the name moves below the film (where it's shown anyway), the buttons draw in, and the lock
        // goes; sideways, all as it was.
        View castLabel = findViewById(R.id.castLabel);
        FrameLayout.LayoutParams cl = (FrameLayout.LayoutParams) castLabel.getLayoutParams();
        cl.bottomMargin = up ? dp(58) : dp(104);
        castLabel.setLayoutParams(cl);
        View center = findViewById(R.id.center);
        center.setScaleX(up ? 0.8f : 1f);
        center.setScaleY(up ? 0.8f : 1f);
        title.setVisibility(up ? View.INVISIBLE : View.VISIBLE);
        detail.setVisibility(up || current == null || current.detail.isEmpty() ? View.GONE : View.VISIBLE);
        findViewById(R.id.lock).setVisibility(up ? View.GONE : View.VISIBLE);
        findViewById(R.id.pip).setVisibility(up ? View.GONE : View.VISIBLE);
        next.setVisibility(up || queue.isEmpty() ? View.GONE : View.VISIBLE);
        if (up) speedNow.setVisibility(View.GONE);
        else if (rate != 1f) speedNow.setVisibility(View.VISIBLE);
        View top = findViewById(R.id.topBar), bottom = findViewById(R.id.bottomBar);
        if (topPad == null) topPad = new int[]{top.getPaddingTop(), bottom.getPaddingBottom(), bottom.getPaddingLeft(), seek.getPaddingLeft()};
        top.setPadding(top.getPaddingLeft(), up ? dp(2) : topPad[0], top.getPaddingRight(), top.getPaddingBottom());
        // Upright: the seek bar runs the video's whole width along its bottom edge; the time and the
        // full screen button keep a little room from the sides.
        bottom.setPadding(up ? 0 : topPad[2], bottom.getPaddingTop(), up ? 0 : topPad[2], up ? 0 : topPad[1]);
        seek.setPadding(up ? 0 : topPad[3], seek.getPaddingTop(), up ? 0 : topPad[3], seek.getPaddingBottom());
        View timeRow = (View) time.getParent();
        timeRow.setPadding(up ? dp(12) : 0, 0, up ? dp(4) : 0, 0);
        ViewGroup.LayoutParams sl = seek.getLayoutParams();
        sl.height = up ? dp(20) : dp(34);
        seek.setLayoutParams(sl);
        // VLC is told its area changed, so the picture fills the new box.
        attachVideo(up);
        root.post(this::sizeVideo);
        // The corner button says what it'll do: full screen upright, back out of it sideways.
        ((ImageButton) findViewById(R.id.fit)).setImageResource(up ? R.drawable.ic_fullscreen : R.drawable.ic_fullscreen_exit);
        findViewById(R.id.fit).setContentDescription(up ? "Full screen" : "Leave full screen");
        forTV();
    }

    // VLC draws into two surfaces, the picture and its subtitles over it, attached once for the whole film (changing
    // them mid-film freezes the picture). The player sizes them itself to the film's shape and the space it has:
    // VLC's own sizing assumes a film on an upright phone fills the screen, and draws it a third too small in the
    // upright box. Being VLC's ordinary surfaces, subtitles show and HDR stays HDR.
    private boolean attached;
    private int videoW, videoH, sarNum = 1, sarDen = 1;

    // Sound but a black picture, now and then (1 in 5 on a Sansui TV), fixed by opening the film again: the film was
    // started before Android had made the picture's surface, and the decoder came up with nowhere to draw. So the
    // first film waits for the surface (2 s at most), and if a film with a picture still has nowhere to show it 4 s
    // after it starts, it's opened again where it is (twice at most for a film).
    private boolean surfaceReady;
    private Runnable afterSurface;
    private final Runnable surfaceLate = () -> {
        Runnable r = afterSurface; afterSurface = null;
        if (r != null) { Log.w(TAG, "[play] picture surface not ready after 2 s: starting anyway"); r.run(); }
    };
    private int noPicture, vouts; // vouts: where VLC is drawing the picture (0: nowhere), from its Vout event
    private String noPictureFor = "";

    private void whenPicture(Runnable r) {
        if (surfaceReady) { r.run(); return; }
        afterSurface = r;
        ui.postDelayed(surfaceLate, 2000);
    }

    private final Runnable pictureCheck = () -> {
        if (player == null || !player.isPlaying() || player.getVideoTracksCount() <= 0 || vouts > 0) return;
        if (noPicture >= 2) { Log.w(TAG, "[play] still no picture in " + current.path + " after 2 reopens"); return; }
        noPicture++;
        long at = player.getTime();
        Log.w(TAG, "[play] sound but no picture in " + current.path + " at " + clock(at) + ": opening it again (" + noPicture + ")");
        load(current, at / 1000.0);
    };

    private void attachVideo(boolean up) {
        if (player == null || attached) return;
        android.view.SurfaceView pic = findViewById(R.id.videoSurface), subs = findViewById(R.id.subsSurface);
        subs.setZOrderMediaOverlay(true);
        subs.getHolder().setFormat(android.graphics.PixelFormat.TRANSLUCENT);
        org.videolan.libvlc.interfaces.IVLCVout vout = player.getVLCVout();
        vout.setVideoView(pic);
        vout.setSubtitlesView(subs);
        vout.addCallback(new org.videolan.libvlc.interfaces.IVLCVout.Callback() {
            @Override public void onSurfacesCreated(org.videolan.libvlc.interfaces.IVLCVout o) {
                surfaceReady = true;
                Log.i(TAG, "[play] picture surface ready");
                Runnable r = afterSurface; afterSurface = null;
                if (r != null) { ui.removeCallbacks(surfaceLate); r.run(); }
            }
            @Override public void onSurfacesDestroyed(org.videolan.libvlc.interfaces.IVLCVout o) { surfaceReady = false; }
        });
        vout.attachViews((v, width, height, visibleWidth, visibleHeight, num, den) -> {
            videoW = visibleWidth > 0 ? visibleWidth : width;
            videoH = visibleHeight > 0 ? visibleHeight : height;
            sarNum = num > 0 ? num : 1;
            sarDen = den > 0 ? den : 1;
            sizeVideo();
        });
        findViewById(R.id.video).addOnLayoutChangeListener((v, l, t, r, b, ol, ot, or, ob) -> {
            if (r - l != or - ol || b - t != ob - ot) sizeVideo();
        });
        attached = true;
    }

    // The picture in the space it has: fitted whole (black bars where the shapes differ), filling it (cropped),
    // stretched to 16:9, or at its own size; upright, always fitted to the box.
    private void sizeVideo() {
        View area = findViewById(R.id.video);
        int aw = area.getWidth(), ah = area.getHeight();
        if (aw == 0 || ah == 0 || player == null) return;
        player.getVLCVout().setWindowSize(aw, ah);
        if (videoW == 0 || videoH == 0) return;
        double ratio = (double) videoW * sarNum / sarDen / videoH;
        int mode = upright() ? 0 : fit;
        double w = aw, h = ah;
        switch (mode) {
            case 1: // fill: cover the whole area
                if (aw / (double) ah < ratio) w = ah * ratio; else h = aw / ratio;
                break;
            case 2: // 16:9
                ratio = 16.0 / 9.0;
                if (aw / (double) ah < ratio) h = aw / ratio; else w = ah * ratio;
                break;
            case 3: // its own size
                w = videoW * (double) sarNum / sarDen;
                h = videoH;
                break;
            default: // fit whole
                if (aw / (double) ah < ratio) h = aw / ratio; else w = ah * ratio;
        }
        for (int id : new int[]{R.id.videoSurface, R.id.subsSurface}) {
            View sv = findViewById(id);
            FrameLayout.LayoutParams lp = (FrameLayout.LayoutParams) sv.getLayoutParams();
            lp.width = (int) Math.ceil(w);
            lp.height = (int) Math.ceil(h);
            lp.gravity = Gravity.CENTER;
            sv.setLayoutParams(lp);
        }
    }

    // The button in the corner: sideways and full screen, or back upright, then free to turn with the phone again.
    private void toggleFullscreen() {
        // Decided by how the screen is drawn right now (what the button shows), and asked again shortly if the phone
        // hasn't turned: the request can be lost while the screen is busy rotating.
        boolean toLandscape = getResources().getDisplayMetrics().widthPixels < getResources().getDisplayMetrics().heightPixels;
        forced = toLandscape ? 1 : 2;
        int want = toLandscape ? ActivityInfo.SCREEN_ORIENTATION_SENSOR_LANDSCAPE : ActivityInfo.SCREEN_ORIENTATION_PORTRAIT;
        setRequestedOrientation(want);
        ui.postDelayed(() -> {
            boolean wide = getResources().getDisplayMetrics().widthPixels > getResources().getDisplayMetrics().heightPixels;
            if (forced != 0 && wide != toLandscape) setRequestedOrientation(want);
        }, 1500);
        if (tilt == null) {
            tilt = new android.view.OrientationEventListener(this) {
                @Override public void onOrientationChanged(int deg) {
                    if (forced == 0 || deg == ORIENTATION_UNKNOWN) return;
                    // Auto-rotate off: the phone's own setting is respected, and the button's choice stays.
                    if (android.provider.Settings.System.getInt(getContentResolver(), android.provider.Settings.System.ACCELEROMETER_ROTATION, 0) == 0) return;
                    boolean sideways = (deg > 60 && deg < 120) || (deg > 240 && deg < 300);
                    boolean upright = deg < 30 || deg > 330;
                    // Once the phone is held the way the button chose, turning it is free again.
                    if ((forced == 1 && sideways) || (forced == 2 && upright)) {
                        forced = 0;
                        ui.postDelayed(() -> { if (forced == 0) setRequestedOrientation(ActivityInfo.SCREEN_ORIENTATION_FULL_USER); }, 600);
                    }
                }
            };
        }
        if (tilt.canDetectOrientation()) tilt.enable();
        showControls();
    }

    private int forced; // the button's choice still holding: 1 landscape, 2 portrait
    private android.view.OrientationEventListener tilt;

    // What's below the film. A film: its name, details and story, then More like this. A series: the episode, then
    // what comes next, or More like this; after the last episode there is, only More like this.
    private void fillBelow() {
        if (belowList == null) return;
        belowList.removeAllViews();
        boolean series = about != null ? "tv".equals(about.optString("kind")) : !queue.isEmpty();
        // The name, one line of what it is, and (a film) its story in two lines, a tap opening the rest. Nothing else.
        TextView name = text(series ? current.title : about != null ? about.optString("title", current.title) : current.title, 19, 0xFFFFFFFF, true, 0);
        name.setMaxLines(2);
        name.setEllipsize(android.text.TextUtils.TruncateAt.END);
        belowList.addView(name);
        String meta = series ? current.detail : about != null ? about.optString("meta", current.detail) : current.detail;
        if (!meta.isEmpty()) {
            TextView m = text(meta, 13, 0x99EBEBF5, false, dp(4));
            m.setSingleLine(true);
            m.setEllipsize(android.text.TextUtils.TruncateAt.END);
            belowList.addView(m);
        }
        if (!series && about != null && !about.optString("overview").isEmpty()) {
            TextView o = text(about.optString("overview"), 14, 0xB3EBEBF5, false, dp(12));
            o.setLineSpacing(0, 1.2f);
            o.setMaxLines(2);
            o.setEllipsize(android.text.TextUtils.TruncateAt.END);
            o.setOnClickListener(v -> o.setMaxLines(o.getMaxLines() == 2 ? 40 : 2));
            belowList.addView(o);
        }
        boolean hasSimilar = similar != null && similar.length() > 0;
        boolean hasNext = series && !queue.isEmpty();
        if (hasNext && hasSimilar) belowList.addView(switcher());
        if (hasNext && (!showSimilar || !hasSimilar)) {
            if (!hasSimilar) belowList.addView(section("Up next"));
            for (int k = 0; k < queue.size() && k < 30; k++) belowList.addView(episodeRow(queue.get(k)));
        } else if (hasSimilar) {
            if (!hasNext) belowList.addView(section("More like this"));
            belowList.addView(similarGrid());
        }
    }

    // Up next | More like this, as the web app's segmented switch.
    private View switcher() {
        LinearLayout seg = new LinearLayout(this);
        seg.setPadding(dp(3), dp(3), dp(3), dp(3));
        seg.setBackground(round(0x14FFFFFF, 999));
        String[] names = {"Up next", "More like this"};
        for (int k = 0; k < 2; k++) {
            boolean on = (k == 1) == showSimilar;
            TextView b = text(names[k], 14, 0xFFFFFFFF, on, 0);
            b.setGravity(Gravity.CENTER);
            b.setPadding(dp(16), dp(8), dp(16), dp(8));
            if (on) b.setBackground(round(0x33FFFFFF, 999));
            int pick = k;
            b.setOnClickListener(v -> { showSimilar = pick == 1; fillBelow(); });
            seg.addView(b, new LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1));
        }
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        lp.topMargin = dp(22);
        lp.bottomMargin = dp(10);
        seg.setLayoutParams(lp);
        return seg;
    }

    private View section(String name) {
        TextView t = text(name, 17, 0xFFFFFFFF, true, 0);
        t.setPadding(0, dp(26), 0, dp(12));
        return t;
    }

    // An episode to come: its picture, name and details, as on the title page; a tap plays it now.
    private View episodeRow(Item it) {
        LinearLayout r = new LinearLayout(this);
        r.setGravity(Gravity.CENTER_VERTICAL);
        r.setPadding(0, dp(8), 0, dp(8));
        r.setBackground(getDrawable(android.R.drawable.list_selector_background));
        ImageView still = new ImageView(this);
        still.setScaleType(ImageView.ScaleType.CENTER_CROP);
        still.setBackground(round(0x1AFFFFFF, 10));
        still.setClipToOutline(true);
        r.addView(still, new LinearLayout.LayoutParams(dp(128), dp(72)));
        picture(it.still, still);
        LinearLayout words = new LinearLayout(this);
        words.setOrientation(LinearLayout.VERTICAL);
        words.setPadding(dp(14), 0, 0, 0);
        TextView t = text(it.title, 15, 0xFFFFFFFF, true, 0);
        t.setMaxLines(2);
        t.setEllipsize(android.text.TextUtils.TruncateAt.END);
        words.addView(t);
        r.addView(words, new LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1));
        r.setOnClickListener(v -> {
            int at = queue.indexOf(it);
            if (at < 0) return;
            if (!ended) report(true);
            for (int k = 0; k < at; k++) queue.remove(0);
            stopUpNext();
            load(queue.remove(0), 0);
            showControls();
            below.smoothScrollTo(0, 0);
        });
        return r;
    }

    // Posters, three across, as the title page's More like this; a tap opens that title in V-alt.
    private View similarGrid() {
        android.widget.GridLayout g = new android.widget.GridLayout(this);
        g.setColumnCount(3);
        int w = getResources().getDisplayMetrics().widthPixels, gap = dp(10);
        int cw = (w - dp(40) - gap * 2) / 3;
        for (int k = 0; k < similar.length() && k < 15; k++) {
            JSONObject x = similar.optJSONObject(k);
            if (x == null) continue;
            LinearLayout cell = new LinearLayout(this);
            cell.setOrientation(LinearLayout.VERTICAL);
            ImageView p = new ImageView(this);
            p.setScaleType(ImageView.ScaleType.CENTER_CROP);
            p.setBackground(round(0x1AFFFFFF, 12));
            p.setClipToOutline(true);
            cell.addView(p, new LinearLayout.LayoutParams(cw, cw * 3 / 2));
            picture(x.optString("poster"), p);
            p.setContentDescription(x.optString("title"));
            android.widget.GridLayout.LayoutParams lp = new android.widget.GridLayout.LayoutParams();
            lp.width = cw;
            lp.setMargins(0, 0, k % 3 == 2 ? 0 : gap, gap);
            cell.setLayoutParams(lp);
            cell.setOnClickListener(v -> {
                MainActivity main = MainActivity.current.get();
                if (main == null) return;
                if (player.isPlaying()) player.pause();
                report(true);
                main.openTitle(x);
                finish();
            });
            g.addView(cell);
        }
        return g;
    }

    private void picture(String url, ImageView into) {
        if (url == null || url.isEmpty()) return;
        String abs = url.startsWith("http") ? url : base == null ? "" : base + url.replaceFirst("^/", "");
        if (abs.isEmpty()) return;
        images.execute(() -> {
            try {
                byte[] b = getBytes(abs);
                Bitmap bm = BitmapFactory.decodeByteArray(b, 0, b.length);
                if (bm != null) ui.post(() -> into.setImageBitmap(bm));
            } catch (Exception ignored) {
            }
        });
    }

    private TextView text(String s, int sp, int color, boolean bold, int top) {
        TextView t = new TextView(this);
        t.setText(s);
        t.setTextSize(android.util.TypedValue.COMPLEX_UNIT_SP, sp);
        t.setTextColor(color);
        if (bold) t.setTypeface(android.graphics.Typeface.create("sans-serif", android.graphics.Typeface.BOLD));
        t.setPadding(0, top, 0, 0);
        return t;
    }

    private android.graphics.drawable.GradientDrawable round(int color, int radius) {
        android.graphics.drawable.GradientDrawable g = new android.graphics.drawable.GradientDrawable();
        g.setColor(color);
        g.setCornerRadius(dp(radius));
        return g;
    }

    // ---- Trickplay: the film's frames every ten seconds, on a few sheets fetched as it starts ----

    private int trickEvery, trickCols, trickRows, trickW, trickH, trickCount;
    private android.graphics.BitmapRegionDecoder[] trickSheets;
    private final LruCache<Integer, Bitmap> trickFrames = new LruCache<>(64);
    private String trickFor = "";

    private Bitmap trickFrame(long ms) {
        android.graphics.BitmapRegionDecoder[] sheets = trickSheets;
        if (sheets == null || trickEvery <= 0 || trickCount <= 0) return null;
        int n = (int) Math.min(trickCount - 1, ms / 1000 / trickEvery);
        Bitmap b = trickFrames.get(n);
        if (b != null) return b;
        int per = trickCols * trickRows, sheet = n / per, i = n % per;
        if (sheet >= sheets.length || sheets[sheet] == null) return null;
        int x = (i % trickCols) * trickW, y = (i / trickCols) * trickH;
        try {
            b = sheets[sheet].decodeRegion(new android.graphics.Rect(x, y, x + trickW, y + trickH), null);
        } catch (Exception e) {
            return null;
        }
        if (b != null) trickFrames.put(n, b);
        return b;
    }

    // Fetched as a film starts: from the phone for a download, else from V-alt, which makes them if it hasn't yet
    // (asked again every minute while it does).
    private void loadTrick(Item it) {
        trickSheets = null;
        trickFrames.evictAll();
        trickFor = it.path;
        net.execute(() -> {
            try {
                MainActivity.Trickplay t;
                if (!it.trick.isEmpty()) {
                    t = MainActivity.Trickplay.read(new java.io.File(it.trick));
                } else {
                    if (base == null || base.isEmpty() || it.path.isEmpty()) return;
                    t = MainActivity.Trickplay.fetch(base, it.path);
                    if (t.sheets == null) {
                        if (t.working) ui.postDelayed(() -> { if (trickFor.equals(it.path) && trickSheets == null) loadTrick(it); }, 60000);
                        return;
                    }
                }
                JSONObject meta = t.meta;
                byte[][] data = t.sheets;
                android.graphics.BitmapRegionDecoder[] dec = new android.graphics.BitmapRegionDecoder[data.length];
                for (int k = 0; k < data.length; k++) dec[k] = regionDecoder(data[k]);
                int every = meta.getInt("interval"), cols = meta.getInt("cols"), rows = meta.getInt("rows"), w = meta.getInt("w"), h = meta.getInt("h"), count = meta.getInt("count");
                ui.post(() -> {
                    if (!trickFor.equals(it.path)) return;
                    trickEvery = every; trickCols = cols; trickRows = rows; trickW = w; trickH = h; trickCount = count;
                    trickSheets = dec;
                });
            } catch (Exception ignored) {
                // No frames: scrubbing asks V-alt for each, as before.
            }
        });
    }

    private static byte[] getBytes(String url) throws Exception { return VaultApi.getBytes(url, 6000, 20000); }

    private static String get(String url) throws Exception { return VaultApi.get(url, 6000, 20000); }

    private Bitmap fetchFrame(String path, int at) {
        try {
            byte[] b = VaultApi.getBytes(base + "api/media/frame?path=" + URLEncoder.encode(path, "UTF-8") + "&t=" + at, 4000, 8000);
            return BitmapFactory.decodeByteArray(b, 0, b.length);
        } catch (Exception e) {
            return null;
        }
    }

    // ---- Sheets: settings, and each list of choices ----

    private void settings() {
        openSheet("Settings");
        row(R.drawable.ic_speed, "Playback speed", speedName(rate), this::speeds);
        row(R.drawable.ic_cc, "Subtitles", trackName(false), this::captions);
        row(R.drawable.ic_track, "Audio", trackName(true), () -> tracks(true));
        row(R.drawable.ic_fullscreen, "Picture", FIT_NAMES[fit], this::fits);
        row(R.drawable.ic_cc, "Subtitle timing", delayName(DELAYS[delayIndex]), this::delays);
        row(R.drawable.ic_timer, "Sleep timer", sleepName(SLEEP[sleepIndex]), this::sleeps);
    }

    private void speeds() {
        openSheet("Playback speed");
        for (float s : SPEEDS) choice(speedName(s), s == rate, () -> {
            rate = s;
            player.setRate(s);
            speedNow.setText(speedName(s));
            speedNow.setVisibility(s == 1f || upright() ? View.GONE : View.VISIBLE);
            closeSheet();
        });
    }

    private void captions() { tracks(false); }

    // Subtitles on from the start, as last left (on unless turned off): English if the film has it, else its first.
    private void autoSubtitles() {
        if (player == null) return;
        boolean on = getSharedPreferences("valt", MODE_PRIVATE).getBoolean("subs", true);
        MediaPlayer.TrackDescription[] list = player.getSpuTracks();
        if (!on) { if (player.getSpuTrack() != -1) player.setSpuTrack(-1); return; }
        if (list == null || player.getSpuTrack() != -1) return;
        // In the language wanted first (as the NAS's owner chose it, English until told), else the first.
        java.util.List<String> words = new java.util.ArrayList<>();
        try {
            org.json.JSONArray a = new org.json.JSONArray(getSharedPreferences("valt", MODE_PRIVATE).getString("langWords", "[\"en\",\"eng\",\"english\"]"));
            for (int i = 0; i < a.length(); i++) words.add(java.util.regex.Pattern.quote(a.getString(i)));
        } catch (org.json.JSONException ignored) {
            words.add("en");
        }
        java.util.regex.Pattern wanted = java.util.regex.Pattern.compile(".*\\b(" + String.join("|", words) + ")\\b.*");
        MediaPlayer.TrackDescription pick = null;
        for (MediaPlayer.TrackDescription t : list) {
            if (t.id == -1) continue;
            String n = t.name == null ? "" : t.name.toLowerCase(java.util.Locale.ROOT);
            if (pick == null) pick = t;
            if (wanted.matcher(n).matches()) { pick = t; break; }
        }
        if (pick != null) player.setSpuTrack(pick.id);
    }

    // Audio and subtitle tracks: the file's own, named as it names them.
    private void tracks(boolean audio) {
        MediaPlayer.TrackDescription[] list = audio ? player.getAudioTracks() : player.getSpuTracks();
        openSheet(audio ? "Audio" : "Subtitles");
        if (list == null || list.length == 0) {
            note(audio ? "This file has one audio track." : "This file has no subtitles.");
            return;
        }
        int now = audio ? player.getAudioTrack() : player.getSpuTrack();
        for (MediaPlayer.TrackDescription t : list) {
            choice(t.id == -1 ? "Off" : t.name, t.id == now, () -> {
                if (audio) player.setAudioTrack(t.id);
                else {
                    player.setSpuTrack(t.id);
                    getSharedPreferences("valt", MODE_PRIVATE).edit().putBoolean("subs", t.id != -1).apply();
                }
                closeSheet();
            });
        }
    }

    private void fits() {
        openSheet("Picture");
        for (int i = 0; i < FITS.length; i++) {
            int f = i;
            choice(FIT_NAMES[i], i == fit, () -> { setFit(f); closeSheet(); });
        }
    }

    private void delays() {
        openSheet("Subtitle timing");
        for (int i = 0; i < DELAYS.length; i++) {
            int d = i;
            choice(delayName(DELAYS[i]), i == delayIndex, () -> {
                delayIndex = d;
                player.setSpuDelay(DELAYS[d] * 1000);
                closeSheet();
            });
        }
    }

    private void sleeps() {
        openSheet("Sleep timer");
        for (int i = 0; i < SLEEP.length; i++) {
            int s = i;
            choice(sleepName(SLEEP[i]), i == sleepIndex, () -> {
                sleepIndex = s;
                ui.removeCallbacks(sleep);
                if (SLEEP[s] > 0) ui.postDelayed(sleep, SLEEP[s] * 60000L);
                closeSheet();
                if (SLEEP[s] != 0) flash(R.drawable.ic_timer, "Sleep timer: " + sleepName(SLEEP[s]).toLowerCase(Locale.ROOT));
            });
        }
    }

    private final Runnable sleep = () -> {
        sleepIndex = 0;
        if (player.isPlaying()) player.pause();
        report(true);
        finish();
    };

    // Casting: TVs on the Wi-Fi, found as soon as the player opens.
    private void findTVs() {
        try {
            for (RendererDiscoverer.Description d : RendererDiscoverer.list(vlc)) {
                RendererDiscoverer rd = new RendererDiscoverer(vlc, d.name);
                rd.setEventListener(ev -> {
                    RendererItem item = ev.getItem();
                    if (ev.type == RendererDiscoverer.Event.ItemAdded) {
                        item.retain();
                        tvs.add(item);
                    } else if (ev.type == RendererDiscoverer.Event.ItemDeleted) {
                        // The one kept from when it was found is let go of too, unless it's the one playing.
                        for (RendererItem t : new ArrayList<>(tvs)) {
                            if (t.equals(item) && t != tv) { tvs.remove(t); t.release(); }
                        }
                    }
                    updateCastIcon();
                });
                // One that can't start (no network, say) is let go of properly: VLC brings the whole app down when
                // an unreleased one is cleaned up.
                if (rd.start()) discoverers.add(rd);
                else rd.release();
            }
        } catch (Exception ignored) {
        }
        cast.setAlpha(0.55f);
    }

    private void castSheet() {
        openSheet("Play on");
        boolean onTV = tv != null || remote != null;
        choice("This phone", !onTV, () -> { castTo(null); closeSheet(); }, R.drawable.ic_phone);
        // The V-alt TV app: it plays the film from V-alt itself, so the phone can be put away.
        if (tvSeen >= 0 && tvSeen < 90 && !current.path.isEmpty()) choice("TV · V-alt app", false, () -> { closeSheet(); sendToTVApp(); }, R.drawable.ic_tv);
        for (MediaRouter.RouteInfo r : new ArrayList<>(routes)) {
            choice(r.getName(), remote != null && r.getName().equals(castName), () -> { closeSheet(); castToRoute(r); }, R.drawable.ic_tv);
        }
        // No Google Cast on this phone: VLC's own casting, from the phone.
        if (castCtx == null) for (RendererItem item : new ArrayList<>(tvs)) choice(item.displayName, item.equals(tv), () -> { castTo(item); closeSheet(); }, R.drawable.ic_tv);
        if (routes.isEmpty() && tvs.isEmpty() && tvSeen < 0) note("Looking for TVs on this Wi-Fi… A Chromecast or Google TV shows here when it's on.");
        else if (routes.isEmpty()) note("Looking for Chromecast devices on this Wi-Fi…");
    }

    // Back to the phone, from VLC's casting or from Google Cast, where the TV had got to.
    private void castTo(RendererItem item) {
        if (item == null && remote != null) {
            long at = now();
            leaveRemote();
            castCtx.getSessionManager().endCurrentSession(true);
            load(current, at / 1000.0);
            showControls();
            return;
        }
        if (item == null ? tv == null : item.equals(tv)) return;
        long at = player.getTime();
        tv = item;
        player.stop();
        player.setRenderer(item);
        casting.setVisibility(item == null ? View.GONE : View.VISIBLE);
        castingName.setText(item == null ? "" : "Playing on " + item.displayName + " from this phone");
        stage.setVisibility(item == null ? View.VISIBLE : View.INVISIBLE);
        cast.setImageResource(item == null ? R.drawable.ic_cast : R.drawable.ic_cast_on);
        load(current, at / 1000.0);
        showControls();
    }

    // ---- Google Cast ----

    // Google Cast is set up off the main thread (it's slow the first time), so the film starts at once.
    private void startCast(boolean fromCast) {
        try {
            CastContext.getSharedInstance(this, net).addOnSuccessListener(this, c -> {
                if (isFinishing() || isDestroyed()) return;
                castCtx = c;
                castReady();
                CastSession cs = c.getSessionManager().getCurrentCastSession();
                if (fromCast) {
                    if (cs != null) becomeRemote(cs);
                    else finish();
                }
            }).addOnFailureListener(this, e -> { if (fromCast) finish(); });
        } catch (Exception e) {
            castCtx = null; // no Google Play services: VLC's casting only
            if (fromCast) finish();
        }
    }

    private void castReady() {
        router = MediaRouter.getInstance(this);
        router.addCallback(castCtx.getMergedSelector(), routesChanged, MediaRouter.CALLBACK_FLAG_REQUEST_DISCOVERY);
        castCtx.getSessionManager().addSessionManagerListener(sessions, CastSession.class);
        listRoutes();
        // Whether the V-alt TV app is about, for the sheet.
        if (base != null && !base.isEmpty()) net.execute(() -> {
            try {
                String body = VaultApi.get(base + "api/cast/status", 4000, 4000);
                long seen = new JSONObject(body).optLong("tvSeen", -1);
                ui.post(() -> { tvSeen = seen; updateCastIcon(); });
            } catch (Exception ignored) {
            }
        });
    }

    private final MediaRouter.Callback routesChanged = new MediaRouter.Callback() {
        @Override public void onRouteAdded(MediaRouter r, MediaRouter.RouteInfo route) { listRoutes(); }
        @Override public void onRouteRemoved(MediaRouter r, MediaRouter.RouteInfo route) { listRoutes(); }
        @Override public void onRouteChanged(MediaRouter r, MediaRouter.RouteInfo route) { listRoutes(); }
    };

    private void listRoutes() {
        routes.clear();
        if (router == null || castCtx == null) return;
        for (MediaRouter.RouteInfo r : router.getRoutes()) {
            if (!r.isDefault() && !r.isBluetooth() && r.isEnabled() && r.matchesSelector(castCtx.getMergedSelector())) routes.add(r);
        }
        updateCastIcon();
    }

    private void updateCastIcon() {
        boolean any = !routes.isEmpty() || !tvs.isEmpty() || (tvSeen >= 0 && tvSeen < 90);
        cast.setAlpha(any || tv != null || remote != null ? 1f : 0.55f);
    }

    private void castToRoute(MediaRouter.RouteInfo r) {
        if (current.path.isEmpty() || base == null || base.isEmpty()) { flash(null, "Casting needs your V-alt"); return; }
        castName = r.getName();
        Log.i(TAG, "[cast] " + current.path + " to " + castName);
        flash(null, "Connecting to " + castName + "…");
        CastSession cs = castCtx.getSessionManager().getCurrentCastSession();
        if (cs != null && cs.isConnected() && r.isSelected()) castLoad(cs);
        else router.selectRoute(r); // castLoad follows once the TV is ready
    }

    private final SessionManagerListener<CastSession> sessions = new SessionManagerListener<CastSession>() {
        @Override public void onSessionStarted(CastSession s, String id) { if (!castName.isEmpty()) castLoad(s); }
        @Override public void onSessionResumed(CastSession s, boolean was) { if (remote == null && s.getRemoteMediaClient() != null && s.getRemoteMediaClient().hasMediaSession()) becomeRemote(s); }
        @Override public void onSessionEnded(CastSession s, int err) {
            // Stopped from the TV or the notification: back on the phone, paused where it got to.
            if (remote == null) return;
            long at = now();
            leaveRemote();
            load(current, at / 1000.0);
            player.pause();
        }
        @Override public void onSessionStartFailed(CastSession s, int err) {
            castReport("connect-failed", err, com.google.android.gms.cast.CastStatusCodes.getStatusCodeString(err));
            castName = "";
            flash(null, "Couldn't connect to the TV");
        }
        @Override public void onSessionStarting(CastSession s) { }
        @Override public void onSessionEnding(CastSession s) { }
        @Override public void onSessionResuming(CastSession s, String id) { }
        @Override public void onSessionResumeFailed(CastSession s, int err) { }
        @Override public void onSessionSuspended(CastSession s, int reason) { }
    };

    private boolean castFailed, castStarted;

    // How a cast went, for V-alt's log: the TV tells V-alt nothing itself, so a failed cast can be looked into there.
    private void castReport(String stage, int code, String detail) {
        if (base == null || base.isEmpty() || current == null) return;
        String tv = castName, p = current.path;
        net.execute(() -> {
            try {
                JSONObject o = new JSONObject();
                o.put("path", p).put("stage", stage).put("tv", tv).put("code", code).put("detail", detail == null ? "" : detail);
                VaultApi.post(base + "api/cast/report", o.toString(), 5000, 5000);
            } catch (Exception ignored) {
                // only a record; the cast goes on either way
            }
        });
    }

    // Asks V-alt for the film's link for the TV, and has the TV play it from where the phone was.
    private void castLoad(CastSession cs) {
        castLoadFrom(cs, remote != null ? now() : player.getTime());
    }

    private void castLoadFrom(CastSession cs, long at) {
        Item it = current;
        net.execute(() -> {
            try {
                VaultApi.Answer a = VaultApi.post(base + "api/cast/link", "{\"path\":" + JSONObject.quote(it.path) + "}", 8000, 20000);
                int code = a.code;
                JSONObject o = new JSONObject(a.body);
                if (code == 409) { ui.post(() -> cantCast(o)); return; }
                if (code != 200) throw new Exception(o.optString("error", "HTTP " + code));
                ArrayList<MediaTrack> tracks = new ArrayList<>();
                JSONArray t = o.optJSONArray("tracks");
                for (int i = 0; t != null && i < t.length(); i++) {
                    JSONObject x = t.getJSONObject(i);
                    tracks.add(new MediaTrack.Builder(i + 1, MediaTrack.TYPE_TEXT).setSubtype(MediaTrack.SUBTYPE_SUBTITLES)
                            .setContentId(x.optString("url")).setContentType("text/vtt").setName(x.optString("name", x.optString("lang")))
                            .setLanguage(x.optString("lang")).build());
                }
                com.google.android.gms.cast.MediaMetadata meta = new com.google.android.gms.cast.MediaMetadata(com.google.android.gms.cast.MediaMetadata.MEDIA_TYPE_MOVIE);
                meta.putString(com.google.android.gms.cast.MediaMetadata.KEY_TITLE, it.title);
                if (!it.detail.isEmpty()) meta.putString(com.google.android.gms.cast.MediaMetadata.KEY_SUBTITLE, it.detail);
                JSONObject custom = new JSONObject();
                custom.put("path", it.path);
                custom.put("title", it.title);
                custom.put("detail", it.detail);
                custom.put("base", base);
                if (about != null) custom.put("about", about);
                MediaInfo info = new MediaInfo.Builder(o.getString("url")).setStreamType(MediaInfo.STREAM_TYPE_BUFFERED)
                        .setContentType("video/mp4").setMetadata(meta).setMediaTracks(tracks).setCustomData(custom).build();
                MediaLoadRequestData.Builder req = new MediaLoadRequestData.Builder().setMediaInfo(info).setAutoplay(true).setCurrentTime(at);
                if (!it.subtitle.isEmpty() && !tracks.isEmpty()) req.setActiveTrackIds(new long[]{1});
                ui.post(() -> {
                    RemoteMediaClient rc = cs.getRemoteMediaClient();
                    if (rc == null) { flash(null, "Couldn't connect to the TV"); return; }
                    castFailed = false;
                    castStarted = false;
                    castReport("sent", 0, o.optString("url").replaceAll("/s/[^/]+/", "/s/…/"));
                    rc.load(req.build()).setResultCallback(res -> {
                        if (res.getStatus().isSuccess()) return;
                        castFailed = true;
                        int why = res.getStatus().getStatusCode();
                        String msg = res.getStatus().getStatusMessage();
                        castReport("load-failed", why, msg == null ? com.google.android.gms.cast.CastStatusCodes.getStatusCodeString(why) : msg);
                        flash(null, castName + " couldn't load it (" + com.google.android.gms.cast.CastStatusCodes.getStatusCodeString(why) + ")");
                    });
                    becomeRemote(cs);
                });
            } catch (Exception e) {
                castReport("link-failed", 0, String.valueOf(e.getMessage()));
                ui.post(() -> {
                    flash(null, offline ? "Casting needs your V-alt to be reachable" : "Couldn't cast this one");
                    castCtx.getSessionManager().endCurrentSession(true);
                    castName = "";
                });
            }
        });
    }

    // A file an older Chromecast can't play as it is: V-alt can repackage it (minutes), or this phone can stream it.
    private void cantCast(JSONObject why) {
        String name = castName;
        MediaRouter.RouteInfo route = null;
        for (MediaRouter.RouteInfo r : routes) if (r.getName().equals(name)) route = r;
        MediaRouter.RouteInfo again = route;
        castCtx.getSessionManager().endCurrentSession(true);
        castName = "";
        openSheet("Can't play on " + name);
        note(why.optString("error", "This TV can't play this file."));
        if (why.optBoolean("prepare")) {
            choice("Prepare for TV", false, () -> getReady(name, again), R.drawable.ic_tv);
        }
        // The same TV as VLC's own search found it: by its name however it's written, or the only TV it found.
        RendererItem same = null;
        String want = name.replaceAll("\\s+", "").toLowerCase(java.util.Locale.ROOT);
        for (RendererItem item : new ArrayList<>(tvs)) {
            String got = item.displayName.replaceAll("\\s+", "").toLowerCase(java.util.Locale.ROOT);
            if (got.equals(want) || got.contains(want) || want.contains(got)) { same = item; break; }
        }
        if (same == null && tvs.size() == 1) same = tvs.get(0);
        if (same != null) {
            RendererItem tvItem = same;
            choice("Stream from phone", false, () -> { closeSheet(); castTo(tvItem); }, R.drawable.ic_phone);
        } else {
            note("Streaming it from this phone is offered once the phone has found the TV too. Try again in a moment.");
        }
    }

    // Getting a film ready for the TV, watched in the sheet: how far it's got, and then it plays on the TV by itself,
    // from where the phone was.
    private void getReady(String name, MediaRouter.RouteInfo route) {
        openSheet("Getting it ready for " + name);
        TextView line = text("Starting…", 15, 0xFFFFFFFF, true, 0);
        line.setPadding(dp(20), dp(6), dp(20), dp(10));
        sheetList.addView(line);
        ProgressBar bar = new ProgressBar(this, null, android.R.attr.progressBarStyleHorizontal);
        bar.setMax(1000);
        bar.setProgressTintList(android.content.res.ColorStateList.valueOf(0xFF0A84FF));
        bar.setProgressBackgroundTintList(android.content.res.ColorStateList.valueOf(0x33FFFFFF));
        LinearLayout.LayoutParams bp = new LinearLayout.LayoutParams(ViewGroup.LayoutParams.MATCH_PARENT, dp(6));
        bp.setMargins(dp(20), 0, dp(20), dp(10));
        sheetList.addView(bar, bp);
        note("The picture and sound are kept as they are; only the file around them changes, so it plays on every device. You can keep watching here meanwhile.");
        String path = current.path;
        // Its own thread: getting a film ready can take up to an hour, and the player's other requests (frames,
        // progress, casting) mustn't wait behind it.
        prepare.execute(() -> {
            try {
                VaultApi.Answer a = VaultApi.post(base + "api/cast/prepare", "{\"path\":" + JSONObject.quote(path) + "}", 8000, 15000);
                if (!a.ok()) { ui.post(() -> line.setText(a.why("Couldn't start that."))); return; }
            } catch (Exception e) {
                ui.post(() -> line.setText("Couldn't reach your V-alt. Try again in a moment."));
                return;
            }
            try {
                JSONObject st = VaultApi.waitFor(() -> {
                    JSONObject s = new JSONObject(get(base + "api/cast/prepare?path=" + URLEncoder.encode(path, "UTF-8")));
                    if (!"working".equals(s.optString("state"))) return s;
                    double done = s.optDouble("done", 0);
                    ui.post(() -> { line.setText("Getting it ready · " + Math.round(done * 100) + "%"); bar.setProgress((int) (done * 1000)); });
                    return null;
                }, 1500, 30 * 60_000, this::isFinishing);
                if ("done".equals(st.optString("state"))) {
                    String np = st.optString("new", path);
                    ui.post(() -> readyThenCast(np, route, line));
                } else {
                    ui.post(() -> line.setText(st.optString("error", "That didn't work.")));
                }
            } catch (InterruptedException left) {
                // The player closed: nothing to show it on.
            } catch (java.util.concurrent.TimeoutException slow) {
                ui.post(() -> line.setText("Taking too long. It carries on on the NAS; try the TV again later."));
            } catch (Exception e) {
                ui.post(() -> line.setText("That didn't work."));
            }
        });
    }

    // Ready: this film is the new file now (the old one is in the Trash), and it goes to the TV.
    private void readyThenCast(String newPath, MediaRouter.RouteInfo route, TextView line) {
        try {
            JSONObject o = new JSONObject();
            o.put("url", base + "api/file?path=" + URLEncoder.encode(newPath, "UTF-8"));
            o.put("subtitle", current.subtitle);
            o.put("title", current.title);
            o.put("detail", current.detail);
            o.put("path", newPath);
            o.put("still", current.still);
            current = new Item(o);
        } catch (Exception ignored) {
        }
        line.setText("Ready. Playing on the TV…");
        ui.postDelayed(() -> {
            closeSheet();
            if (route != null) castToRoute(route);
            else flash(null, "Ready. Cast it again to play it on the TV.");
        }, 700);
    }

    private RemoteMediaClient.Callback remoteState;
    private final RemoteMediaClient.ProgressListener remoteProgress = (at, total) -> {
        if (total > 0 && total != length) { length = total; seek.setMax((int) (length / 1000)); }
        lastTime = at;
        if (!dragging) {
            seek.setProgress((int) (at / 1000));
            time.setText(clock(at) + "  /  " + clock(length));
        }
        report(false);
    };

    // The phone as the TV's remote: the same controls, driving the TV.
    private void becomeRemote(CastSession cs) {
        RemoteMediaClient rc = cs.getRemoteMediaClient();
        if (rc == null) return;
        if (remote == rc) { showControls(); return; } // the next episode, on the same TV
        if (player.isPlaying()) player.pause();
        player.stop();
        remote = rc;
        CastDevice d = cs.getCastDevice();
        castName = d != null ? d.getFriendlyName() : castName;
        remoteState = new RemoteMediaClient.Callback() {
            @Override public void onStatusUpdated() {
                if (remote == null) return;
                boolean playing = remote.isPlaying();
                playPause.setImageResource(playing ? R.drawable.ic_pause : R.drawable.ic_play);
                loading.setVisibility(remote.isBuffering() ? View.VISIBLE : View.GONE);
                if (remote.getPlayerState() == MediaStatus.PLAYER_STATE_IDLE && remote.getIdleReason() == MediaStatus.IDLE_REASON_ERROR && !castFailed) {
                    castFailed = true;
                    castReport("tv-error", MediaStatus.IDLE_REASON_ERROR, "the TV stopped with an error");
                    flash(null, castName + " couldn't play it");
                }
                if (remote.getPlayerState() == MediaStatus.PLAYER_STATE_PLAYING && !castStarted) {
                    castStarted = true;
                    castReport("playing", 0, "");
                }
                if (remote.getPlayerState() == MediaStatus.PLAYER_STATE_IDLE && remote.getIdleReason() == MediaStatus.IDLE_REASON_FINISHED && !ended) {
                    ended = true;
                    report(true);
                    // A series goes on to its next episode on the TV, as it would on the phone.
                    CastSession now = castCtx == null ? null : castCtx.getSessionManager().getCurrentCastSession();
                    if (!queue.isEmpty() && now != null) {
                        current = queue.remove(0);
                        ended = false;
                        length = 0;
                        title.setText(current.title);
                        detail.setText(current.detail);
                        lastTime = 0;
                        castLoadFrom(now, 0);
                    }
                }
            }
        };
        rc.registerCallback(remoteState);
        rc.addProgressListener(remoteProgress, 1000);
        casting.setVisibility(View.VISIBLE);
        castingName.setText("Playing on " + castName);
        if (about != null) picture(about.optString("backdrop", about.optString("poster")), findViewById(R.id.castArt));
        stage.setVisibility(View.INVISIBLE);
        loading.setVisibility(View.GONE);
        cast.setImageResource(R.drawable.ic_cast_on);
        updateCastIcon();
        showControls();
    }

    private void leaveRemote() {
        if (remote != null) {
            remote.removeProgressListener(remoteProgress);
            if (remoteState != null) remote.unregisterCallback(remoteState);
        }
        remote = null;
        castName = "";
        casting.setVisibility(View.GONE);
        stage.setVisibility(View.VISIBLE);
        cast.setImageResource(R.drawable.ic_cast);
        updateCastIcon();
    }

    // What the TV is playing, when the player is opened from the cast notification.
    private Item castingNow() {
        try {
            CastContext c = CastContext.getSharedInstance(this);
            CastSession cs = c.getSessionManager().getCurrentCastSession();
            MediaInfo mi = cs == null || cs.getRemoteMediaClient() == null ? null : cs.getRemoteMediaClient().getMediaInfo();
            if (mi == null || mi.getCustomData() == null) return null;
            JSONObject cd = mi.getCustomData();
            JSONObject o = new JSONObject();
            o.put("url", mi.getContentId());
            o.put("title", cd.optString("title"));
            o.put("detail", cd.optString("detail"));
            o.put("path", cd.optString("path"));
            getIntent().putExtra("base", cd.optString("base"));
            about = cd.optJSONObject("about");
            return new Item(o);
        } catch (Exception e) {
            return null;
        }
    }

    // The V-alt TV app picks it up from V-alt and plays it from where the phone was.
    private void sendToTVApp() {
        long at = player.getTime();
        net.execute(() -> {
            String why;
            try {
                VaultApi.Answer a = VaultApi.post(base + "api/cast", "{\"path\":" + JSONObject.quote(current.path) + ",\"resume\":" + (at / 1000.0) + "}", 8000, 15000);
                why = a.ok() ? null : a.why("V-alt couldn't send it");
            } catch (Exception e) {
                why = "Couldn't reach your V-alt";
            }
            String no = why;
            ui.post(() -> {
                if (no != null) { flash(null, no); return; }
                player.pause();
                report(true);
                flash(R.drawable.ic_tv, "Playing on your TV");
                ui.postDelayed(this::finish, 1200);
            });
        });
    }

    private void openSheet(String name) {
        sheetTitle.setText(name);
        sheetList.removeAllViews();
        ui.removeCallbacks(hide);
        if (sheetScrim.getVisibility() != View.VISIBLE) {
            sheetScrim.setVisibility(View.VISIBLE);
            View s = findViewById(R.id.sheet);
            s.setTranslationY(dp(40));
            s.setAlpha(0f);
            s.animate().translationY(0).alpha(1f).setDuration(180).start();
        }
    }

    private void closeSheet() {
        sheetScrim.setVisibility(View.GONE);
        immersive();
        showControls();
    }

    private void row(int icon, String label, String value, Runnable open) {
        LinearLayout r = line(icon, label);
        TextView v = new TextView(this);
        v.setText(value);
        v.setTextColor(0x99FFFFFF);
        v.setTextSize(TypedValue.COMPLEX_UNIT_SP, 14);
        v.setMaxLines(1);
        r.addView(v);
        ImageView chev = new ImageView(this);
        chev.setImageResource(R.drawable.ic_chevron);
        chev.setAlpha(0.5f);
        r.addView(chev, new LinearLayout.LayoutParams(dp(20), dp(20)));
        r.setOnClickListener(x -> open.run());
        sheetList.addView(r);
    }

    private void choice(String label, boolean on, Runnable pick) { choice(label, on, pick, 0); }

    private void choice(String label, boolean on, Runnable pick, int icon) {
        LinearLayout r = line(icon, label);
        ImageView tick = new ImageView(this);
        tick.setImageResource(R.drawable.ic_check);
        tick.setColorFilter(0xFF0A84FF);
        tick.setVisibility(on ? View.VISIBLE : View.INVISIBLE);
        r.addView(tick, new LinearLayout.LayoutParams(dp(22), dp(22)));
        r.setOnClickListener(x -> pick.run());
        sheetList.addView(r);
    }

    private void note(String text) {
        TextView t = new TextView(this);
        t.setText(text);
        t.setTextColor(0x99FFFFFF);
        t.setTextSize(TypedValue.COMPLEX_UNIT_SP, 14);
        t.setPadding(dp(20), dp(8), dp(20), dp(14));
        sheetList.addView(t);
    }

    private LinearLayout line(int icon, String label) {
        LinearLayout r = new LinearLayout(this);
        r.setOrientation(LinearLayout.HORIZONTAL);
        r.setGravity(Gravity.CENTER_VERTICAL);
        r.setPadding(dp(20), 0, dp(16), 0);
        r.setMinimumHeight(dp(50));
        TypedValue bg = new TypedValue();
        getTheme().resolveAttribute(android.R.attr.selectableItemBackground, bg, true);
        r.setBackgroundResource(bg.resourceId);
        if (icon != 0) {
            ImageView i = new ImageView(this);
            i.setImageResource(icon);
            LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(dp(22), dp(22));
            lp.setMarginEnd(dp(16));
            r.addView(i, lp);
        }
        TextView t = new TextView(this);
        t.setText(label);
        t.setTextColor(0xFFFFFFFF);
        t.setTextSize(TypedValue.COMPLEX_UNIT_SP, 15);
        t.setMaxLines(1);
        r.addView(t, new LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f));
        return r;
    }

    private String trackName(boolean audio) {
        MediaPlayer.TrackDescription[] list = audio ? player.getAudioTracks() : player.getSpuTracks();
        int now = audio ? player.getAudioTrack() : player.getSpuTrack();
        if (list != null) for (MediaPlayer.TrackDescription t : list) if (t.id == now) return t.id == -1 ? "Off" : t.name;
        return audio ? "" : "Off";
    }

    private static String speedName(float s) {
        return s == 1f ? "Normal" : (s == (int) s ? String.valueOf((int) s) : String.valueOf(s)) + "×";
    }

    private static String delayName(long ms) {
        return ms == 0 ? "In time" : (ms > 0 ? "+" : "−") + Math.abs(ms) / 1000.0 + " s";
    }

    private static String sleepName(int m) {
        return m == 0 ? "Off" : m == -1 ? "End of this one" : m + " minutes";
    }

    // ---- Locking: nothing reacts to touch until unlocked ----

    private void lock(boolean on) {
        locked = on;
        unlock.setVisibility(View.GONE);
        if (on) {
            hideControls();
            flash(R.drawable.ic_lock, "Locked");
        } else {
            showControls();
        }
    }

    private void showUnlock() {
        unlock.setVisibility(View.VISIBLE);
        unlock.removeCallbacks(hideUnlock);
        unlock.postDelayed(hideUnlock, 2500);
    }

    private final Runnable hideUnlock = () -> unlock.setVisibility(View.GONE);

    // ---- Controls and the pill ----

    private final Runnable hide = this::hideControls;
    private final Runnable hidePill = () -> pill.animate().alpha(0f).setDuration(200).withEndAction(() -> pill.setVisibility(View.GONE)).start();

    private void showControls() {
        if (locked) return;
        controls.setVisibility(View.VISIBLE);
        controls.animate().alpha(1f).setDuration(150).start();
        ui.removeCallbacks(hide);
        // From across the room, controls stay a little longer.
        if (player != null && player.isPlaying()) ui.postDelayed(hide, tvHere ? 5000 : 3500);
        if (partyOn) partyFacesFill();
    }

    private void hideControls() {
        if (dragging) return;
        ui.removeCallbacks(hide);
        controls.animate().alpha(0f).setDuration(200).withEndAction(() -> { controls.setVisibility(View.GONE); if (partyOn) partyFacesFill(); }).start();
    }

    private void flash(Integer icon, String text) {
        pill.setText(text);
        pill.setCompoundDrawablesRelativeWithIntrinsicBounds(icon == null ? 0 : icon, 0, 0, 0);
        pill.animate().cancel();
        pill.setAlpha(1f);
        pill.setVisibility(View.VISIBLE);
        pill.removeCallbacks(hidePill);
        pill.postDelayed(hidePill, 1100);
    }

    private int dp(float v) {
        return Math.round(TypedValue.applyDimension(TypedValue.COMPLEX_UNIT_DIP, v, getResources().getDisplayMetrics()));
    }

    private static String clock(long ms) {
        long s = Math.max(0, ms / 1000), h = s / 3600, m = (s % 3600) / 60;
        return h > 0 ? String.format(Locale.ROOT, "%d:%02d:%02d", h, m, s % 60) : String.format(Locale.ROOT, "%d:%02d", m, s % 60);
    }

    private void immersive() {
        if (Build.VERSION.SDK_INT >= 30) {
            WindowInsetsController c = getWindow().getInsetsController();
            // Upright: the phone's bars stay (hiding them brings Android's "Viewing full screen" notice
            // over the film); sideways, the film has the whole screen.
            if (c != null && upright()) {
                c.show(WindowInsets.Type.systemBars());
            } else if (c != null) {
                c.hide(WindowInsets.Type.systemBars());
                c.setSystemBarsBehavior(WindowInsetsController.BEHAVIOR_SHOW_TRANSIENT_BARS_BY_SWIPE);
            }
        } else {
            getWindow().getDecorView().setSystemUiVisibility(View.SYSTEM_UI_FLAG_IMMERSIVE_STICKY | View.SYSTEM_UI_FLAG_FULLSCREEN
                    | View.SYSTEM_UI_FLAG_HIDE_NAVIGATION | View.SYSTEM_UI_FLAG_LAYOUT_STABLE
                    | View.SYSTEM_UI_FLAG_LAYOUT_FULLSCREEN | View.SYSTEM_UI_FLAG_LAYOUT_HIDE_NAVIGATION);
        }
    }

    @Override
    public void onWindowFocusChanged(boolean focus) {
        super.onWindowFocusChanged(focus);
        if (focus) immersive();
    }

    @Override
    public void onBackPressed() {
        if (partyPanelKind == 1 || partyPanelKind == 2) partyPanelHide();
        else if (partyPanelKind == 3) partyDone();
        else if (sheetScrim.getVisibility() == View.VISIBLE) closeSheet();
        else if (tvHere && controlsShown()) hideControls(); // on a TV, Back puts the controls away first
        else if (partyOn) partyLeaveAsk(); // leaving the party is asked first
        else super.onBackPressed();
    }

    // ---- On a TV: the remote ----

    private boolean tvHere;

    private boolean controlsShown() {
        return controls.getVisibility() == View.VISIBLE && controls.getAlpha() > 0.5f;
    }

    /** On a TV: what only a phone has (locking the screen, picture in picture, turning it, casting) goes, and each
     *  button shows a ring when the remote is on it. */
    private void forTV() {
        tvHere = MainActivity.onTV(this);
        if (!tvHere) return;
        for (int id : new int[]{R.id.lock, R.id.pip, R.id.fit, R.id.cast}) findViewById(id).setVisibility(View.GONE);
        for (int id : new int[]{R.id.back, R.id.cc, R.id.settings, R.id.rewind, R.id.playpause, R.id.forward, R.id.next, R.id.seek}) {
            View v = findViewById(id);
            v.setFocusable(true);
            if (id != R.id.seek) v.setForeground(getDrawable(R.drawable.tv_focus));
        }
    }

    /** The remote: with the controls away, OK plays or pauses, left and right go back or on 10 seconds, up and down
     *  bring the controls; with them showing, the arrows move between buttons (left and right on the timeline skip),
     *  and any press keeps them up. Media keys work either way. */
    @Override
    public boolean dispatchKeyEvent(android.view.KeyEvent e) {
        int k = e.getKeyCode();
        boolean down = e.getAction() == android.view.KeyEvent.ACTION_DOWN;
        switch (k) {
            case android.view.KeyEvent.KEYCODE_MEDIA_PLAY_PAUSE:
            case android.view.KeyEvent.KEYCODE_MEDIA_PLAY:
            case android.view.KeyEvent.KEYCODE_MEDIA_PAUSE:
                if (down && e.getRepeatCount() == 0) {
                    boolean playing = player != null && player.isPlaying();
                    if (k == android.view.KeyEvent.KEYCODE_MEDIA_PLAY_PAUSE || (k == android.view.KeyEvent.KEYCODE_MEDIA_PLAY) != playing) toggle();
                    showControls();
                }
                return true;
            case android.view.KeyEvent.KEYCODE_MEDIA_FAST_FORWARD:
            case android.view.KeyEvent.KEYCODE_MEDIA_REWIND:
                if (down) { skip(k == android.view.KeyEvent.KEYCODE_MEDIA_REWIND ? -30 : 30); flash(null, k == android.view.KeyEvent.KEYCODE_MEDIA_REWIND ? "−30 s" : "+30 s"); }
                return true;
        }
        if (partyOn && k == android.view.KeyEvent.KEYCODE_MENU) { if (down) partyLogShow(); return true; }
        if (partyPanelKind != 0) return super.dispatchKeyEvent(e); // the panel's own buttons
        if (!tvHere || sheetScrim.getVisibility() == View.VISIBLE || locked) return super.dispatchKeyEvent(e);
        boolean ok = k == android.view.KeyEvent.KEYCODE_DPAD_CENTER || k == android.view.KeyEvent.KEYCODE_ENTER || k == android.view.KeyEvent.KEYCODE_NUMPAD_ENTER;
        boolean side = k == android.view.KeyEvent.KEYCODE_DPAD_LEFT || k == android.view.KeyEvent.KEYCODE_DPAD_RIGHT;
        boolean upDown = k == android.view.KeyEvent.KEYCODE_DPAD_UP || k == android.view.KeyEvent.KEYCODE_DPAD_DOWN;
        if (!controlsShown()) {
            if (!down) return ok || side || upDown || super.dispatchKeyEvent(e);
            // A party's button over the film (Start without, Try again: OK; Catch up: down), and the log (up, paused).
            if (partyAct != null && partyButton.getVisibility() == View.VISIBLE && e.getRepeatCount() == 0
                    && ("catchup".equals(partyAct) ? k == android.view.KeyEvent.KEYCODE_DPAD_DOWN : ok)) { partyPress(); return true; }
            if (partyOn && k == android.view.KeyEvent.KEYCODE_DPAD_UP && party != null && party.optString("state").equals("paused")) { partyLogShow(); return true; }
            if (ok) {
                if (e.getRepeatCount() == 0) { toggle(); flash(player != null && player.isPlaying() ? R.drawable.ic_pause : R.drawable.ic_play, player != null && player.isPlaying() ? "Paused" : "Playing"); }
                showControls();
                playPause.requestFocus();
                return true;
            }
            if (side) {
                int by = k == android.view.KeyEvent.KEYCODE_DPAD_LEFT ? -10 : 10;
                if (e.getRepeatCount() > 6) by *= 3; // held: faster
                skip(by);
                flash(null, by < 0 ? "−" + (-by) + " s" : "+" + by + " s");
                return true;
            }
            if (upDown) {
                showControls();
                playPause.requestFocus();
                return true;
            }
            return super.dispatchKeyEvent(e);
        }
        // Controls showing: they stay while the remote is used.
        if (down && (ok || side || upDown)) showControls();
        if (side && getCurrentFocus() == seek) {
            if (down) skip(k == android.view.KeyEvent.KEYCODE_DPAD_LEFT ? -10 : 10);
            return true;
        }
        if (getCurrentFocus() == null && (ok || side || upDown)) {
            playPause.requestFocus();
            return true;
        }
        return super.dispatchKeyEvent(e);
    }

    // Picture in picture: the film keeps playing in a corner while the phone does something else.
    private void pip() {
        if (tv != null || remote != null || tvHere) return; // on the TV already, or it is one
        try {
            enterPictureInPictureMode(pipParams(true));
        } catch (Exception ignored) {
        }
    }

    private static final String PIP_TOGGLE = "io.github.pranshur.valt.PIP_TOGGLE";
    private final BroadcastReceiver pipToggle = new BroadcastReceiver() {
        @Override public void onReceive(Context c, Intent i) { toggle(); }
    };

    // The window's shape and its one button; set again as it plays and pauses, so leaving the app while it plays
    // shrinks it into the corner by itself, and leaving while paused doesn't.
    private PictureInPictureParams pipParams(boolean playing) {
        PictureInPictureParams.Builder b = new PictureInPictureParams.Builder().setAspectRatio(new Rational(16, 9));
        PendingIntent pi = PendingIntent.getBroadcast(this, 1, new Intent(PIP_TOGGLE).setPackage(getPackageName()), PendingIntent.FLAG_IMMUTABLE);
        android.graphics.drawable.Icon icon = android.graphics.drawable.Icon.createWithResource(this, playing ? R.drawable.ic_pause : R.drawable.ic_play);
        b.setActions(java.util.Collections.singletonList(new android.app.RemoteAction(icon, playing ? "Pause" : "Play", playing ? "Pause" : "Play", pi)));
        if (Build.VERSION.SDK_INT >= 31) b.setAutoEnterEnabled(playing && tv == null && remote == null).setSeamlessResizeEnabled(true);
        return b.build();
    }

    private void pipState(boolean playing) {
        try { setPictureInPictureParams(pipParams(playing)); } catch (Exception ignored) { }
    }

    @Override
    protected void onUserLeaveHint() {
        super.onUserLeaveHint();
        if (Build.VERSION.SDK_INT < 31 && player != null && player.isPlaying()) pip();
    }

    @Override
    public void onPictureInPictureModeChanged(boolean inPip, Configuration config) {
        super.onPictureInPictureModeChanged(inPip, config);
        arrange();
        if (inPip) {
            ui.removeCallbacks(hide);
            controls.setVisibility(View.GONE);
            pill.setVisibility(View.GONE);
            sheetScrim.setVisibility(View.GONE);
            setZoom(1f);
        }
    }

    @Override
    protected void onStart() {
        super.onStart();
        partyVisible = true; // back: the party's stream opens again (and the NAS hears they're back)
    }

    @Override
    protected void onStop() {
        super.onStop();
        // Leaving (not shrinking to a corner, nor playing on a TV): stop where it is, and say so.
        if (!isInPictureInPictureMode() && tv == null && remote == null && player != null) {
            if (player.isPlaying()) player.pause();
            report(true);
            if (partyOn) {
                partyVisible = false;
                java.net.HttpURLConnection c = partyConn;
                if (c != null) net.execute(c::disconnect);
            }
        }
    }

    @Override
    protected void onDestroy() {
        super.onDestroy();
        try { unregisterReceiver(noisy); } catch (Exception ignored) { }
        try { unregisterReceiver(pipToggle); } catch (Exception ignored) { }
        if (session != null) session.release();
        if (focus != null) ((AudioManager) getSystemService(AUDIO_SERVICE)).abandonAudioFocusRequest(focus);
        ui.removeCallbacksAndMessages(null);
        if (countdown != null) countdown.cancel();
        net.shutdownNow();
        prepare.shutdownNow();
        images.shutdownNow();
        if (tilt != null) tilt.disable();
        if (router != null) router.removeCallback(routesChanged);
        if (castCtx != null) castCtx.getSessionManager().removeSessionManagerListener(sessions, CastSession.class);
        // Leaving the remote leaves the TV playing.
        if (remote != null) { remote.removeProgressListener(remoteProgress); if (remoteState != null) remote.unregisterCallback(remoteState); }
        for (RendererDiscoverer d : discoverers) { d.stop(); d.release(); }
        for (RendererItem t : tvs) t.release();
        if (partyLeaving) partyLeave();
        else partyQuiet();
        if (player != null) {
            report(true);
            player.stop();
            player.getVLCVout().detachViews();
            player.release();
        }
        if (vlc != null) vlc.release();
    }

    /** How a device follows its party, decided from the party's state and the player's: the one place the rules live,
     *  plain Java so they're tested on the JVM (PartySyncTest). The player carries out what it says. */
    static final class PartySync {
        static final double AHEAD = 6; // seconds loaded ahead a device wants before it says it's ready, and before a wait ends
        static final long LOAD_MOST = 20000; // an older party (no Start without) hears ready after 20 s anyway
        static final long START_WITHOUT = 20000; // the start waits this long for someone slow before Start without shows
        static final long FAR = 3000;  // this far off the party: a jump to it
        static final long NUDGE = 300; // this far off: played a little faster or slower until back in step
        static final long CLOSE = 80;  // in step again
        static final float FAST = 1.05f, SLOW = 0.95f;

        static final class In {
            String state = "", did = "", lost = "";
            long serverNow, at, pos, time, lastCatch, now, loadingSince, loadAt;
            boolean started, playing, loading, moved, loaded, muted;
            boolean late, behind, failed; // this device: joined after the start, watching behind, couldn't open the film
            boolean newParty;             // the NAS has Start without (it says when loading began)
            String slowNames = "";        // who's still loading, for Start without (never this device)
            boolean someoneFailed;        // someone else couldn't open the film: Start without at once
            float rate = 1f;              // the speed it plays at now
            double ahead = -1; // seconds loaded ahead; -1 not known
            String waitName;   // who everyone's waiting for, if anyone
            boolean waitMe;    // it's this device
            double waitAhead = -1;
        }

        static final class Out {
            String text;          // what's shown over the film, or null
            boolean big;          // the countdown's big digits
            boolean board;        // the list of who's ready, while everyone loads
            String button, act;   // a button under it, and what it tells the party ("startwithout", "loading", "catchup")
            boolean pause, play, caught, moved;
            long seekTo = -1;
            int volume = -1;      // 0 silent, 100 back on, -1 as it is
            String tell;          // "loaded"
            double startAt = Double.NaN;
            float rate = Float.NaN; // a new speed, to keep in step
            long next = 1000;
        }

        static Out decide(In in) {
            Out o = new Out();
            if (in.muted) o.volume = 100;
            if (!in.state.equals("playing") && in.rate != 1f) o.rate = 1f;
            switch (in.state) {
                case "loading":
                    // Every device loads the film first: it plays silently until the picture moves, then waits there
                    // until it has AHEAD seconds loaded and says so. The countdown starts once everyone there has.
                    o.volume = in.muted ? -1 : 0;
                    o.next = 300;
                    if (in.failed) {
                        o.text = "Couldn't open the film";
                        o.button = "Try again";
                        o.act = "loading";
                        break;
                    }
                    o.board = in.newParty;
                    if (!in.newParty) o.text = "Loading for everyone…";
                    if (in.newParty && !in.slowNames.isEmpty() && (in.someoneFailed || in.serverNow - in.loadAt >= START_WITHOUT)) {
                        o.button = "Start without " + in.slowNames;
                        o.act = "startwithout";
                    }
                    if (!in.started) { o.startAt = in.pos / 1000.0; break; }
                    if (in.loaded) { o.pause = true; break; }
                    if (!in.moved) {
                        if (in.playing && in.time > in.pos + 300 && !in.loading) { o.pause = true; o.moved = true; }
                        else if (!in.playing) o.play = true;
                        break;
                    }
                    o.pause = true;
                    // Ready with enough loaded; with an older NAS (no Start without) after 20 s whatever.
                    if (in.ahead < 0 || in.ahead >= AHEAD || (!in.newParty && in.now - in.loadingSince > LOAD_MOST)) o.tell = "loaded";
                    break;
                case "playing":
                    long target = in.pos + (in.serverNow - in.at);
                    if (in.serverNow < in.at) {
                        // Everyone starts on the same instant: the count before the film begins, or a moment's hold.
                        long left = in.at - in.serverNow;
                        if (in.did.equals("started")) {
                            o.text = String.valueOf((int) Math.ceil(left / 1000.0));
                            o.big = true;
                        }
                        o.pause = true;
                        if (in.started && Math.abs(in.time - in.pos) > 1500 && !in.loading) o.seekTo = in.pos;
                        if (!in.started) o.startAt = in.pos / 1000.0;
                        o.next = Math.max(10, Math.min(250, left));
                        break;
                    }
                    if (!in.started) {
                        o.startAt = target / 1000.0;
                        if (in.late) o.text = "Catching up with the party…\nNobody's waiting for you";
                        o.play = true;
                        o.next = 300;
                        break;
                    }
                    o.play = true;
                    if (in.behind) {
                        // At its own pace: no jumps, no nudges, until Catch up.
                        if (in.rate != 1f) o.rate = 1f;
                        o.button = "Catch up";
                        o.act = "catchup";
                        break;
                    }
                    long off = in.time - target; // ahead of the party: positive
                    if (in.loading) {
                        if (in.rate != 1f) o.rate = 1f;
                    } else if (Math.abs(off) > FAR && in.now - in.lastCatch > 15000) {
                        // Well off (and at most every 15 s: from afar a jump takes seconds to load): a jump a little
                        // ahead, for the time the jump takes to load.
                        o.seekTo = target + 1500;
                        o.caught = true;
                        if (in.rate != 1f) o.rate = 1f;
                    } else if (Math.abs(off) <= FAR) {
                        // A little off: a touch slower or faster, which nobody notices, until in step.
                        float want = in.rate;
                        if (Math.abs(off) > NUDGE) want = off > 0 ? SLOW : FAST;
                        else if (Math.abs(off) < CLOSE || (in.rate == SLOW && off < 0) || (in.rate == FAST && off > 0)) want = 1f;
                        if (want != in.rate) o.rate = want;
                        o.next = in.rate != 1f || want != 1f ? 250 : 1000;
                    }
                    break;
                case "paused":
                    o.pause = true;
                    String at = clock(in.pos);
                    if (in.waitName != null) {
                        String got = in.waitAhead >= 0 ? "\nLoading · " + (int) Math.min(AHEAD, Math.floor(in.waitAhead)) + " of " + (int) AHEAD + " s" : "";
                        o.text = (in.waitMe ? "Catching up…" : "Waiting for " + in.waitName + "…") + got;
                        o.next = 500;
                    } else if (in.lost.equals("drive")) {
                        o.text = "Paused at " + at + "\nThe NAS lost its drive · checking every 10 s";
                    } else if (in.did.equals("drive back")) {
                        o.text = "Paused at " + at + "\nDrive back · press play for everyone";
                    } else if (in.did.equals("restarted")) {
                        o.text = "Paused at " + at + "\nV-alt restarted · press play for everyone";
                    }
                    if (in.started && Math.abs(in.time - in.pos) > 1500 && !in.loading) o.seekTo = in.pos;
                    break;
                default:
                    break;
            }
            return o;
        }

        /** A line of the party's log in words; me: it was this person. */
        static String line(String did, String who, String note, boolean me) {
            String w = me ? "You" : who;
            switch (did) {
                case "invited": return w + " invited " + ("1".equals(note) ? "someone" : note + " people");
                case "joined": return w + " joined";
                case "declined": return w + " said not now";
                case "started": return w + " started it";
                case "ready": return note.isEmpty() ? "Everyone's ready" : "Started: not everyone loaded in time";
                case "started without": return w + " started without " + note;
                case "paused": return w + " paused";
                case "played": return w + " pressed play";
                case "skipped": {
                    int n = 0;
                    try { n = Integer.parseInt(note); } catch (NumberFormatException ignored) { }
                    String by = Math.abs(n) >= 60 ? clock(Math.abs(n) * 1000L) : Math.abs(n) + " s";
                    return w + (n < 0 ? " went back " : " skipped ") + by;
                }
                case "waiting": return "Waiting for " + (me ? "you" : who);
                case "waited": return "Waited " + note + " s for " + (me ? "you" : who);
                case "dropped": return w + (me ? " dropped" : " dropped · can rejoin");
                case "back": return w + (me ? " are back" : " is back");
                case "left": return w + " left";
                case "moved": return w + " moved to another device";
                case "failed": return w + (me ? " couldn't open it" : " couldn't open it");
                case "behind": return w + (me ? " are watching behind" : " is watching behind");
                case "caught up": return w + " caught up";
                case "too late": return w + " pressed " + ("seek".equals(note) ? "skip" : note) + " too";
                case "film": return w + " put on " + note;
                case "restarted": return "V-alt restarted";
                case "drive lost": return "The NAS lost its drive";
                case "drive back": return "Drive back";
                case "everyone dropped": return "Everyone dropped";
                case "ended": return "Ended · " + note;
                default: return w + " " + did;
            }
        }

        /** Whether a line flashes up over the film when it happens (by someone else): what you'd want to know. */
        static boolean flashes(String did) {
            switch (did) {
                case "paused": case "played": case "skipped": case "joined": case "left": case "dropped": case "back":
                case "waited": case "behind": case "caught up": case "failed": case "started without": case "drive back":
                case "moved": case "film":
                    return true;
                default:
                    return false;
            }
        }
    }
}
