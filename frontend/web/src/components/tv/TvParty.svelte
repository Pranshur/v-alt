<script module>
  // Watch together, the part shared by the TV and the phone. The NAS keeps each party (handleParty and the rest,
  // media.go); this page keeps a live stream open to it and hears the moment anything changes. On the TV, what shows
  // over whatever's on screen is drawn below: an invite (Join, Not now), choosing who to invite (several at once), the
  // lobby (who's in, invited, seen, expired; Start, Invite more, Leave), and Rejoin for a party still on. On a phone
  // the same, in its own way (media/Party.svelte).
  // When it starts, each person's device opens the film in its own player, which follows the party from there
  // (PlayerActivity): on the TV by itself, on a phone when they chose Here. One device per person: someone watching on
  // another device, or who dropped (their player went), isn't opened again by itself; they get Rejoin.
  import { get, post, toast } from "../../helpers/state.svelte.js";
  import { inApp, playInApp } from "../../helpers/state.svelte.js";
  import { dimForFilm } from "../../helpers/media.svelte.js";

  export const party = $state({ leaving: false, now: null, invite: null, left: null, me: "", ver: 0, picking: null, dismissed: {}, launched: {}, skew: 0, tv: false, here: {} });
  let running = false, source = null, onTV = false;

  // This page's own name for itself in a party (a phone's or a browser's), so the TV doesn't open the film too.
  export const webDev = (() => {
    try {
      let d = localStorage.getItem("party-dev");
      if (!d) { d = "web-" + Math.random().toString(36).slice(2, 10); localStorage.setItem("party-dev", d); }
      return d;
    } catch { return "web"; }
  })();

  // The stream: what this person sees now, then again at every change. On a TV it counts as V-alt open on the TV.
  export function watchParties(tv = true) {
    if (running) return;
    running = true;
    onTV = tv;
    console.info("[party] listening" + (tv ? " on the TV" : " on a phone"));
    const open = () => {
      if (!running) return;
      source = new EventSource(`api/party/events${tv ? "?tv=1" : ""}`);
      source.onmessage = (ev) => { try { took(JSON.parse(ev.data)); } catch { /* the next one */ } };
      source.onerror = async () => {
        source?.close();
        source = null;
        // Without the library there are no parties: stop asking.
        try { await get("api/party"); } catch (err) { if (err?.status === 403) { running = false; return; } }
        setTimeout(open, 3000);
      };
    };
    open();
  }
  export const stopParties = () => { running = false; source?.close(); source = null; };

  // Where a party's film is now, in seconds.
  export const partyPos = (p) => (p.state === "playing" ? Math.max(p.pos, p.pos + (Date.now() + party.skew - p.at) / 1000) : p.pos);
  export const meIn = (p) => p?.people.find((x) => x.id === party.me) || null;

  function took(d) {
    if (!d || typeof d.ver !== "number") return;
    const was = party.now;
    party.ver = d.ver;
    party.me = d.me;
    party.skew = d.now - Date.now();
    party.tv = !!d.tv;
    party.now = d.party || null;
    party.invite = d.invite && !party.dismissed[d.invite.id] ? d.invite : null;
    party.left = d.left && !party.dismissed["left:" + d.left.id] ? d.left : null;
    const p = party.now;
    if (p && was?.id === p.id && p.did === "declined" && was.did !== "declined") toast(`${p.by} said not now`);
    if (!p && was && !party.leaving) toast(d.over?.why === "film gone" ? "The film was moved or deleted" : d.over?.why === "drive lost" ? "The NAS's drive didn't come back" : was.state === "lobby" ? "Nobody could join" : "The party is over");
    if (!p) party.leaving = false;
    // Started (or joined after it started): this device opens the film, unless they watch on another one or dropped.
    const me = meIn(p);
    if (p && me && ["loading", "playing", "paused"].includes(p.state) && !party.launched[p.id] && !me.dropped && (onTV ? !me.dev : party.here[p.id])) launch(p);
  }

  // Opens the party's film in the app's player, where the party is now.
  export function launch(p) {
    party.launched[p.id] = true;
    console.info("[party] opening the film");
    if (inApp) {
      if (onTV) dimForFilm();
      playInApp({ path: p.path, title: p.title, name: p.title, start: partyPos(p), party: p.id });
    } else toast("Open V-alt's app to watch together.");
  }

  export async function act(a, pos = 0, id = "", extra = {}) {
    const p = id ? { id } : a === "join" ? party.invite : a === "rejoin" ? party.now || party.left : party.now;
    if (!p) return;
    if (a === "leave") party.leaving = true;
    try { took(await post("api/party/act", { id: p.id, act: a, pos, ...extra })); }
    catch (err) { toast(err.message); }
  }

  // Joining an invite: here (this device watches), or on the TV (the TV opens it).
  export async function join(here) {
    const inv = party.invite;
    if (!inv) return;
    if (here) party.here[inv.id] = true;
    party.dismissed[inv.id] = true;
    await act("join", 0, inv.id, here && !onTV ? { dev: webDev } : {});
  }

  // Back to a party still on: their device opens the film where it is, and joins in step.
  export async function rejoin(here = true) {
    const p = party.now || party.left;
    if (!p) return;
    party.here[p.id] = here;
    await act("rejoin", 0, p.id, here && !onTV ? { dev: webDev } : {});
    if (here && party.now?.id === p.id) launch(party.now);
  }

  export async function invite(item, to) {
    try {
      // Inviting more into the party this person is in, or starting one for the film.
      if (party.now && item.inParty) took(await post("api/party/act", { id: party.now.id, act: "invite", to }));
      else {
        const d = await post("api/party/invite", { path: item.path, title: item.title, to, next: item.next || null, ...(onTV ? {} : { dev: webDev }) });
        if (d?.party) party.here[d.party.id] = !onTV;
        took(d);
      }
      party.picking = null;
    } catch (err) { toast(err.message); }
  }

  // What someone in a lobby is: in, invited (seen or not), turned it down, ran out, left.
  export const partyStatus = (x) => x.in ? (x.dropped ? "Dropped" : "In") : x.left ? "Left" : x.expired ? "Expired" : x.no ? "Not now" : x.saw ? "Invited · seen" : "Invited";
  // The people with someone, for a line: "with Ana and Ravi".
  export const withWhom = (p) => {
    const n = p.people.filter((x) => x.in && x.id !== party.me).map((x) => x.name);
    return n.length ? "with " + (n.length <= 2 ? n.join(" and ") : `${n[0]} and ${n.length - 1} more`) : "";
  };
  export const clock = (s) => { s = Math.max(0, Math.floor(s)); const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), x = s % 60; return (h ? h + ":" + String(m).padStart(2, "0") : m) + ":" + String(x).padStart(2, "0"); };
  // Rejoin: a party they're in but dropped from, or one they left (once, when V-alt opens).
  export const rejoinable = () => {
    const p = party.now, me = meIn(p);
    if (p && me?.dropped && p.state !== "lobby" && !party.dismissed["rejoin:" + p.id]) return p;
    return party.left && p == null ? party.left : null;
  };

  // Shown over the screen, needing the remote.
  export const partyShown = () => !!(party.picking || party.invite || party.now?.state === "lobby" || rejoinable());
</script>

<script>
  import { fade, fly } from "svelte/transition";
  import { cubicOut } from "svelte/easing";
  import { detailsFor } from "../../helpers/media.svelte.js";
  import Icon from "../common/Icon.svelte";

  let people = $state([]);
  let chosen = $state({}); // who's picked to invite
  let at = $state(0); // the person or button the remote is on
  let art = $state({});

  const back_ = $derived(rejoinable());
  const mode = $derived(party.invite ? "invite" : party.picking ? "pick" : party.now?.state === "lobby" ? "lobby" : back_ ? "rejoin" : "");
  const film = $derived(party.invite || party.now || back_ || null);
  const pic = $derived(party.picking?.backdrop || (film ? art[film.path] : ""));
  const ready = $derived(!!party.now && party.now.people.filter((x) => x.in).length >= 2);
  const picked = $derived(Object.keys(chosen).filter((k) => chosen[k]));
  const expired = $derived((party.now?.people || []).filter((x) => !x.in && (x.expired || (x.no && !x.left))).map((x) => x.id));
  // The lobby's buttons, in order.
  const lobbyBtns = $derived([...(ready ? ["start"] : []), "more", ...(expired.length ? ["again"] : []), "leave"]);
  const busyNow = $derived(!!party.now && party.now.state !== "lobby");

  // The film's picture, for an invite and the lobby (the one inviting may have it already).
  $effect(() => {
    const f = film;
    if (!f || f.path in art) return;
    art[f.path] = "";
    const kind = f.path.startsWith(".nas_tvshows") ? "tv" : "movie";
    detailsFor({ kind, title: f.title.replace(/ · .*$/, "") }).then((d) => { if (d?.backdrop) art[f.path] = d.backdrop; }).catch(() => {});
  });
  // Choosing who: everyone with the library, those with V-alt open on a TV first.
  $effect(() => {
    if (!party.picking) return;
    at = 0;
    chosen = {};
    get("api/party/people").then((d) => { people = party.picking?.inParty ? d.filter((x) => !party.now?.people.some((y) => y.id === x.id && y.in)) : d; }).catch((err) => toast(err.message));
  });
  // In the lobby, this TV is ready.
  $effect(() => {
    const p = party.now;
    if (p?.state === "lobby" && !p.people.find((x) => x.id === party.me)?.ready) act("ready");
  });
  $effect(() => { mode; at = 0; });

  // The remote, while something's shown: what the shell hands on (TvShell).
  export function key(k) {
    const n = mode === "pick" ? people.length + 1 : mode === "lobby" ? lobbyBtns.length : 2;
    if (k === "ArrowLeft" || k === "ArrowUp") at = Math.max(0, at - 1);
    else if (k === "ArrowRight" || k === "ArrowDown") at = Math.min(n - 1, at + 1);
    else if (k === "Enter" || k === " ") {
      if (mode === "invite") {
        if (at === 0) join(true);
        else { const id = party.invite.id; party.dismissed[id] = true; party.invite = null; act("decline", 0, id); }
      } else if (mode === "pick") {
        const x = people[at];
        if (at === people.length) { if (picked.length) invite(party.picking, picked); else toast("Choose someone first."); }
        else if (x && !x.can) toast(`${x.name} needs the film library first: turn it on in People.`);
        else if (x) chosen[x.id] = !chosen[x.id];
      } else if (mode === "lobby") {
        const b = lobbyBtns[at];
        if (b === "start") act("start", 0);
        else if (b === "more") party.picking = { path: party.now.path, title: party.now.title, inParty: true };
        else if (b === "again") act("invite", 0, "", { to: expired });
        else act("leave");
      } else if (mode === "rejoin") {
        if (at === 0) rejoin(true);
        else if (party.now) act("leave");
        else party.dismissed["left:" + party.left.id] = true;
      }
    }
  }
  export function back() {
    if (mode === "pick") party.picking = null;
    else if (mode === "invite") { const id = party.invite.id; party.dismissed[id] = true; party.invite = null; act("decline", 0, id); }
    else if (mode === "lobby") act("leave");
    else if (mode === "rejoin") party.dismissed[party.now ? "rejoin:" + party.now.id : "left:" + party.left.id] = true;
    return true;
  }
  // Each person their own colour, the same on every device.
  const hue = (name) => { let h = 0; for (const c of name) h = (h * 31 + c.charCodeAt(0)) % 360; return `linear-gradient(135deg, hsl(${h} 75% 62%), hsl(${(h + 30) % 360} 55% 38%))`; };
  // Who can be invited and who's on a TV, in a line above the list.
  const summary = (list) => {
    const can = list.filter((x) => x.can), now = list.filter((x) => x.online).length;
    return [`${can.length} can join`, now ? `${now} online now` : ""].filter(Boolean).join(" · ");
  };
  const where = (x) => !x.can ? "No film library" : x.busy ? "In another party" : x.tv === "now" ? "Online · TV" : x.online ? "Online" : x.tv === "has" ? "Has V-alt on a TV · gets a notification" : "Gets a phone notification";
</script>

{#if mode}
  <div class="tvp" transition:fade={{ duration: 220 }}>
    {#key pic}<div class="tvp-art" style:background-image={pic ? `url("${pic}")` : "none"} in:fade={{ duration: 400 }}></div>{/key}
    <div class="tvp-shade" class:dim={mode === "invite" || mode === "rejoin"}></div>

    {#if mode === "invite"}
      {@const inv = party.invite}
      <div class="tvp-card" in:fly={{ y: 24, duration: 360, easing: cubicOut }}>
        <p class="tvp-k">Watch together</p>
        <h2>{inv.by} invites you</h2>
        <p class="tvp-sub">{inv.title}{withWhom(inv) ? " · " + withWhom(inv) : ""}{busyNow ? " · you'll leave your party" : ""}</p>
        <div class="tvp-btns">
          <span class="tv-btn" class:tv-focus={at === 0}>{busyNow ? "Leave and join" : inv.state === "lobby" ? "Join" : "Join now"}</span>
          <span class="tv-btn" class:tv-focus={at === 1}>Not now</span>
        </div>
      </div>

    {:else if mode === "rejoin"}
      {@const p = back_}
      <div class="tvp-card" in:fly={{ y: 24, duration: 360, easing: cubicOut }}>
        <p class="tvp-k">Watch together</p>
        <h2>Your party is still on</h2>
        <p class="tvp-sub">{p.title} · {clock(partyPos(p))}{withWhom(p) ? " · " + withWhom(p) : ""}</p>
        <div class="tvp-btns">
          <span class="tv-btn" class:tv-focus={at === 0}><Icon name="play" />Rejoin</span>
          <span class="tv-btn" class:tv-focus={at === 1}>{party.now ? "Leave" : "Not now"}</span>
        </div>
      </div>

    {:else if mode === "pick"}
      <div class="tvp-left"><p class="tvp-k">{party.picking.inParty ? "Invite more" : "Film"}</p><h1>{party.picking.title}</h1></div>
      <div class="tvp-sheet" in:fly={{ x: 30, duration: 320, easing: cubicOut }}>
        <h3>Watch together</h3>
        <p class="tvp-sub">{people.length ? summary(people) : "Nobody else is on this NAS yet."}</p>
        {#each people as x, i (x.id)}
          <div class="tvp-who" class:tv-focus={at === i} class:off={!x.can}>
            <span class="tvp-av" style:background={hue(x.name)}>{x.name.slice(0, 1).toUpperCase()}</span>
            <span class="tvp-grow"><b>{x.name}</b><small>{#if x.online && x.can}<i class="tvp-dot"></i>{/if}{where(x)}</small></span>
            {#if x.can}<span class="tvp-tick" class:on={chosen[x.id]}>{#if chosen[x.id]}<Icon name="check" />{/if}</span>{/if}
          </div>
        {/each}
        <div class="tvp-btns tvp-go"><span class="tv-btn" class:tv-focus={at === people.length}>{picked.length ? `Invite ${picked.length}` : "Invite"}</span></div>
      </div>

    {:else if mode === "lobby"}
      {@const p = party.now}
      <div class="tvp-left"><p class="tvp-k">Watch together</p><h1>{p.title}</h1>
        <p class="tvp-sub">{ready ? "Starts once everyone's in and loaded" : "Waiting for someone to join"}</p></div>
      <div class="tvp-lobby">
        <div class="tvp-people">
          {#each p.people as x (x.id)}
            <div class="tvp-p" class:gone={!x.in && (x.no || x.expired)}>
              <span class="tvp-av big" style:background={hue(x.name)}>{x.name.slice(0, 1).toUpperCase()}</span>
              <b>{x.id === party.me ? "You" : x.name}</b>
              <small class:ok={x.in && !x.dropped} class:warn={x.expired}>{#if x.in && !x.dropped}<Icon name="check" />{/if}{partyStatus(x)}</small>
            </div>
          {/each}
        </div>
        <div class="tvp-btns">
          {#each lobbyBtns as b, i (b)}
            <span class="tv-btn" class:tv-focus={at === i}>{#if b === "start"}<Icon name="play" />Start{:else if b === "more"}Invite more{:else if b === "again"}Invite again{:else}Leave{/if}</span>
          {/each}
        </div>
      </div>
    {/if}
  </div>
{/if}

<style>
  .tvp { position: fixed; inset: 0; z-index: 95; font-family: var(--sans); color: #fff; }
  .tvp-art { position: absolute; inset: 0; background: #0b0d12 center / cover no-repeat; }
  .tvp-shade { position: absolute; inset: 0; background: linear-gradient(90deg, rgba(0, 0, 0, .88), rgba(0, 0, 0, .5) 45%, rgba(0, 0, 0, .15)), linear-gradient(0deg, rgba(0, 0, 0, .85), transparent 55%); }
  .tvp-shade.dim { background: rgba(0, 0, 0, .62); }
  .tvp-k { font-size: .95vw; letter-spacing: .18em; text-transform: uppercase; font-weight: 700; color: rgba(255, 255, 255, .65); }
  .tvp-sub { font-size: 1.15vw; color: rgba(255, 255, 255, .72); margin-top: .8vh; }
  .tvp-left { position: absolute; left: var(--tv-x); top: 24vh; width: 44vw; }
  .tvp-left h1 { font-size: 3.6vw; font-weight: 800; letter-spacing: -.01em; margin: .6vh 0 0; line-height: 1.05; }
  .tvp-card { position: absolute; left: 50%; top: 50%; translate: -50% -50%; width: 40vw; padding: 4.4vh 2.6vw; border-radius: 1.6vw; text-align: center;
    background: var(--tv-glass); backdrop-filter: blur(24px) saturate(1.6); -webkit-backdrop-filter: blur(24px) saturate(1.6); box-shadow: inset 0 0 0 1px rgba(255, 255, 255, .1), 0 3vh 8vh rgba(0, 0, 0, .5); }
  .tvp-card h2 { font-size: 2.3vw; font-weight: 800; margin: 1vh 0 0; }
  .tvp-btns { display: flex; gap: .9vw; margin-top: 3.4vh; justify-content: center; }
  .tvp-lobby .tvp-btns { margin: 0; }
  .tvp-sheet { position: absolute; right: var(--tv-x); top: 20vh; width: 31vw; padding: 3.6vh 1.8vw; border-radius: 1.6vw;
    background: var(--tv-glass); backdrop-filter: blur(24px) saturate(1.6); -webkit-backdrop-filter: blur(24px) saturate(1.6); box-shadow: inset 0 0 0 1px rgba(255, 255, 255, .1); }
  .tvp-sheet h3 { font-size: 1.7vw; font-weight: 800; margin: 0; }
  .tvp-who { display: flex; align-items: center; gap: 1vw; padding: 1.6vh 1vw; border-radius: 1vw; margin-top: 1.2vh; background: rgba(255, 255, 255, .06); transition: transform var(--tv-quick) var(--tv-ease); }
  .tvp-who b { display: block; font-size: 1.25vw; }
  .tvp-who small { font-size: .95vw; opacity: .7; }
  .tvp-who.tv-focus { background: #fff; color: #000; transform: scale(1.03); }
  .tvp-who.off { opacity: .55; }
  .tvp-who.off.tv-focus { opacity: .85; }
  .tvp-av { width: 3.4vw; height: 3.4vw; flex: none; border-radius: 50%; display: grid; place-items: center; font-weight: 800; font-size: 1.4vw;
    background: linear-gradient(135deg, #ff7aa2, #b03a6a); color: #fff; }
  .tvp-av.big { width: 5.6vw; height: 5.6vw; font-size: 2.2vw; }
  .tvp-dot { display: inline-block; width: .55vw; height: .55vw; border-radius: 50%; background: #34c759; margin-right: .4vw; }
  .tvp-lobby { position: absolute; left: var(--tv-x); right: var(--tv-x); bottom: 8vh; display: flex; align-items: flex-end; justify-content: space-between; }
  .tvp-people { display: flex; gap: 1.2vw; }
  .tvp-p { width: 13vw; padding: 2.6vh 1vw; border-radius: 1.4vw; display: flex; flex-direction: column; align-items: center; gap: 1vh;
    background: var(--tv-glass); backdrop-filter: blur(20px); -webkit-backdrop-filter: blur(20px); box-shadow: inset 0 0 0 1px rgba(255, 255, 255, .1); }
  .tvp-p.gone { opacity: .5; }
  .tvp-p b { font-size: 1.2vw; }
  .tvp-p small { font-size: 1vw; color: rgba(255, 255, 255, .7); display: flex; align-items: center; gap: .3vw; }
  .tvp-p small.ok { color: #34c759; font-weight: 700; }
  .tvp-p small.warn { color: #ffd60a; }
  .tvp-grow { flex: 1; min-width: 0; }
  .tvp-tick { width: 2vw; height: 2vw; border-radius: 50%; flex: none; display: grid; place-items: center; box-shadow: inset 0 0 0 2px rgba(255, 255, 255, .45); }
  .tvp-tick.on { background: #fff; color: #000; box-shadow: none; }
  .tvp-who.tv-focus .tvp-tick { box-shadow: inset 0 0 0 2px rgba(0, 0, 0, .4); }
  .tvp-who.tv-focus .tvp-tick.on { background: #000; color: #fff; }
  .tvp-tick :global(svg) { width: 1.2vw; height: 1.2vw; stroke-width: 2.6; }
  .tvp-go { justify-content: flex-start; margin-top: 2.4vh; }
  .tv-btn { display: inline-flex; align-items: center; gap: .6vw; height: 6.6vh; padding: 0 2.1vw; border-radius: 99vw; font-size: var(--tv-body); font-weight: 650;
    background: rgba(255, 255, 255, .18); color: #fff; transition: transform var(--tv-quick) var(--tv-ease), background .15s, color .15s; }
  .tv-btn :global(svg) { width: 1.45vw; height: 1.45vw; stroke-width: 2.4; }
  .tv-btn.tv-focus { transform: scale(var(--tv-grow)); background: #fff; color: #000; box-shadow: var(--tv-lift); }
  .tvp-p small :global(svg) { width: 1vw; height: 1vw; stroke-width: 2.6; }
</style>
