<script module>
  // Watch together, on the TV. The NAS keeps each party (handleParty and the rest, media.go); this TV asks what
  // changed and hears the moment anything does. What shows over whatever's on screen:
  //   - an invite from someone, with Join and Not now;
  //   - choosing who to invite, from a film's page (Watch together);
  //   - the lobby: the film, who's in and who's ready, Start and Leave.
  // On Start, each TV opens the film in its own player, which follows the party from there (PlayerActivity): a pause
  // or skip on one happens on the other. Leaving the player leaves the party.
  import { get, post, toast } from "../../helpers/state.svelte.js";
  import { inApp, playInApp } from "../../helpers/state.svelte.js";
  import { dimForFilm } from "../../helpers/media.svelte.js";

  export const party = $state({ leaving: false, now: null, invite: null, me: "", ver: 0, picking: null, dismissed: {}, launched: {}, skew: 0 });
  let running = false;

  // The loop: asks, and is answered when something changes (or after 25 seconds of nothing).
  // On a phone (tv false) it hears of invites the same way, without counting as a TV to invite.
  export async function watchParties(tv = true) {
    if (running) return;
    running = true;
    console.info("[party] listening" + (tv ? " on the TV" : " on a phone"));
    while (running) {
      try {
        const d = await get(`api/party?${tv ? "tv=1&" : ""}since=${party.ver}`, { timeout: 35000 });
        took(d);
      } catch (err) {
        if (err?.status === 403) { running = false; return; } // without the library, no parties
        await new Promise((r) => setTimeout(r, 5000));
      }
    }
  }
  export const stopParties = () => { running = false; };

  function took(d) {
    if (!d || typeof d.ver !== "number") return;
    const was = party.now;
    party.ver = d.ver;
    party.me = d.me;
    party.skew = d.now - Date.now();
    party.now = d.party || null;
    party.invite = d.invite && !party.dismissed[d.invite.id] ? d.invite : null;
    const p = party.now;
    if (p && was?.id === p.id && p.did === "declined" && was.did !== "declined") toast(`${p.by} said not now`);
    if (!p && was && !party.leaving) toast(was.state === "lobby" ? "Nobody could join" : "The party is over");
    if (!p) party.leaving = false;
    // Started: each TV opens the film; the player follows the party from there. A phone only hears of invites.
    if (!document.documentElement.classList.contains("tv-shell")) return;
    if (p && (p.state === "loading" || p.state === "playing" || p.state === "paused") && !party.launched[p.id]) {
      party.launched[p.id] = true;
      console.info("[party] starting the film");
      if (inApp) {
        dimForFilm();
        playInApp({ path: p.path, title: p.title, name: p.title, start: p.pos, party: p.id });
      } else toast("Open V-alt on the TV to watch together.");
    }
  }

  export async function act(a, pos = 0, id = "") {
    const p = id ? { id } : a === "join" ? party.invite : party.now;
    if (!p) return;
    if (a === "leave") party.leaving = true;
    try { took(await post("api/party/act", { id: p.id, act: a, pos })); }
    catch (err) { toast(err.message); }
  }

  export async function invite(item, to) {
    try {
      took(await post("api/party/invite", { path: item.path, title: item.title, to }));
      party.picking = null;
    } catch (err) { toast(err.message); }
  }

  // Shown over the screen, needing the remote.
  export const partyShown = () => !!(party.picking || party.invite || party.now?.state === "lobby");
</script>

<script>
  import { onMount } from "svelte";
  import { fade, fly } from "svelte/transition";
  import { cubicOut } from "svelte/easing";
  import { detailsFor } from "../../helpers/media.svelte.js";
  import Icon from "../common/Icon.svelte";

  let people = $state([]);
  let at = $state(0); // the person or button the remote is on
  let art = $state({});

  const mode = $derived(party.invite ? "invite" : party.picking ? "pick" : party.now?.state === "lobby" ? "lobby" : "");
  const film = $derived(party.invite || party.now || null);
  const pic = $derived(party.picking?.backdrop || (film ? art[film.path] : ""));
  const others = $derived((party.now?.people || []).filter((x) => x.id !== party.me));
  const ready = $derived(!!party.now && party.now.people.filter((x) => x.in).length >= 2);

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
    get("api/party/people").then((d) => { people = d; }).catch((err) => toast(err.message));
  });
  // In the lobby, this TV is ready.
  $effect(() => {
    const p = party.now;
    if (p?.state === "lobby" && !p.people.find((x) => x.id === party.me)?.ready) act("ready");
  });
  $effect(() => { mode; at = 0; });

  // The remote, while something's shown: what the shell hands on (TvShell).
  export function key(k) {
    const n = mode === "pick" ? people.length : 2;
    if (k === "ArrowLeft" || k === "ArrowUp") at = Math.max(0, at - 1);
    else if (k === "ArrowRight" || k === "ArrowDown") at = Math.min(n - 1, at + 1);
    else if (k === "Enter" || k === " ") {
      if (mode === "invite") {
        const inv = party.invite;
        if (at === 0) act("join");
        else { party.dismissed[inv.id] = true; party.invite = null; act("decline", 0, inv.id); }
      } else if (mode === "pick") {
        const x = people[at];
        if (x && !x.can) toast(`${x.name} needs the film library first: turn it on in People.`);
        else if (x) invite(party.picking, [x.id]);
      }
      else if (mode === "lobby") {
        if (at === 0 && ready) act("start", 0);
        else if (at === 1 || !ready) act("leave");
      }
    }
  }
  export function back() {
    if (mode === "pick") party.picking = null;
    else if (mode === "invite") { const id = party.invite.id; party.dismissed[id] = true; party.invite = null; act("decline", 0, id); }
    else if (mode === "lobby") act("leave");
    return true;
  }
  // Each person their own colour, the same on every TV.
  const hue = (name) => { let h = 0; for (const c of name) h = (h * 31 + c.charCodeAt(0)) % 360; return `linear-gradient(135deg, hsl(${h} 75% 62%), hsl(${(h + 30) % 360} 55% 38%))`; };
  // Who can be invited and who's on a TV, in a line above the list.
  const summary = (list) => {
    const can = list.filter((x) => x.can), now = can.filter((x) => x.tv === "now").length, has = can.filter((x) => x.tv).length;
    return [`${can.length} can be invited`, `${has} with V-alt on a TV`, now ? `${now} on it now` : ""].filter(Boolean).join(" · ");
  };
  const status = (x) => x.no ? "Not now" : !x.in ? "Invited…" : x.ready ? "Ready" : "Joining…";
</script>

{#if mode}
  <div class="tvp" transition:fade={{ duration: 220 }}>
    {#key pic}<div class="tvp-art" style:background-image={pic ? `url("${pic}")` : "none"} in:fade={{ duration: 400 }}></div>{/key}
    <div class="tvp-shade" class:dim={mode === "invite"}></div>

    {#if mode === "invite"}
      {@const inv = party.invite}
      <div class="tvp-card" in:fly={{ y: 24, duration: 360, easing: cubicOut }}>
        <p class="tvp-k">Watch together</p>
        <h2>{inv.by} invites you</h2>
        <p class="tvp-sub">{inv.title}</p>
        <div class="tvp-btns">
          <span class="tv-btn" class:tv-focus={at === 0}>Join</span>
          <span class="tv-btn" class:tv-focus={at === 1}>Not now</span>
        </div>
      </div>

    {:else if mode === "pick"}
      <div class="tvp-left"><p class="tvp-k">Film</p><h1>{party.picking.title}</h1></div>
      <div class="tvp-sheet" in:fly={{ x: 30, duration: 320, easing: cubicOut }}>
        <h3>Watch together</h3>
        <p class="tvp-sub">{people.length ? summary(people) : "Nobody else is on this NAS yet."}</p>
        {#each people as x, i (x.id)}
          <div class="tvp-who" class:tv-focus={at === i} class:off={!x.can}>
            <span class="tvp-av" style:background={hue(x.name)}>{x.name.slice(0, 1).toUpperCase()}</span>
            <span><b>{x.name}</b><small>{#if !x.can}Needs the film library{:else if x.tv === "now"}<i class="tvp-dot"></i>On their TV now{:else if x.tv === "has"}Has V-alt on a TV{:else}No V-alt on a TV yet{/if}</small></span>
          </div>
        {/each}
      </div>

    {:else if mode === "lobby"}
      {@const p = party.now}
      <div class="tvp-left"><p class="tvp-k">Watch together</p><h1>{p.title}</h1>
        <p class="tvp-sub">{ready ? "Starts for everyone at the same moment" : others.every((x) => x.no) ? "Nobody's coming" : "Waiting for them to join"}</p></div>
      <div class="tvp-lobby">
        <div class="tvp-people">
          {#each p.people as x (x.id)}
            <div class="tvp-p" class:gone={x.no}>
              <span class="tvp-av big" style:background={hue(x.name)}>{x.name.slice(0, 1).toUpperCase()}</span>
              <b>{x.id === party.me ? "You" : x.name}</b>
              <small class:ok={x.in && x.ready}>{#if x.in && x.ready}<Icon name="check" />{/if}{status(x)}</small>
            </div>
          {/each}
        </div>
        <div class="tvp-btns">
          {#if ready}<span class="tv-btn" class:tv-focus={at === 0}><Icon name="play" />Start</span>{/if}
          <span class="tv-btn" class:tv-focus={ready ? at === 1 : true}>Leave</span>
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
  .tv-btn { display: inline-flex; align-items: center; gap: .6vw; height: 6.6vh; padding: 0 2.1vw; border-radius: 99vw; font-size: var(--tv-body); font-weight: 650;
    background: rgba(255, 255, 255, .18); color: #fff; transition: transform var(--tv-quick) var(--tv-ease), background .15s, color .15s; }
  .tv-btn :global(svg) { width: 1.45vw; height: 1.45vw; stroke-width: 2.4; }
  .tv-btn.tv-focus { transform: scale(var(--tv-grow)); background: #fff; color: #000; box-shadow: var(--tv-lift); }
  .tvp-p small :global(svg) { width: 1vw; height: 1vw; stroke-width: 2.6; }
</style>
