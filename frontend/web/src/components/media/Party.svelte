<script>
  // Watch together on a phone (and in a browser): what the TV draws in TvParty, the phone's way. Over every page:
  //   - an invite: Not now, On my TV (when V-alt is open on their TV), Here;
  //   - choosing who to invite (several at once), from a film's page;
  //   - the lobby, for a party this phone is watching: who's in, invited, seen, expired; Start, Invite more, Leave;
  //   - Rejoin, for a party still on that they dropped from (or left).
  // The rules (who opens the film, and where) are TvParty's, shared.
  import Icon from "../common/Icon.svelte";
  import { get, toast } from "../../helpers/state.svelte.js";
  import { party, act, join, rejoin, invite, rejoinable, partyPos, partyStatus, withWhom, clock } from "../tv/TvParty.svelte";

  let people = $state([]);
  let chosen = $state({});
  const picked = $derived(Object.keys(chosen).filter((k) => chosen[k]));
  const inv = $derived(party.invite);
  const lobby = $derived(party.now?.state === "lobby" && party.here[party.now.id] ? party.now : null);
  const back = $derived(rejoinable());
  const busyNow = $derived(!!party.now && party.now.state !== "lobby");
  const ready = $derived(!!lobby && lobby.people.filter((x) => x.in).length >= 2);
  const expired = $derived((lobby?.people || []).filter((x) => !x.in && (x.expired || (x.no && !x.left))).map((x) => x.id));

  $effect(() => {
    if (!party.picking) return;
    chosen = {};
    people = [];
    get("api/party/people").then((d) => { people = party.picking?.inParty ? d.filter((x) => !party.now?.people.some((y) => y.id === x.id && y.in)) : d; }).catch((err) => toast(err.message));
  });
  // In the lobby, this phone is ready.
  $effect(() => {
    const p = lobby;
    if (p && !p.people.find((x) => x.id === party.me)?.ready) act("ready");
  });

  const hue = (name) => { let h = 0; for (const c of name) h = (h * 31 + c.charCodeAt(0)) % 360; return `linear-gradient(135deg, hsl(${h} 75% 62%), hsl(${(h + 30) % 360} 55% 38%))`; };
  const where = (x) => !x.can ? "No film library" : x.busy ? "In another party" : x.tv === "now" ? "Online · TV" : x.online ? "Online" : "Gets a phone notification";
  function decline() { const id = inv.id; party.dismissed[id] = true; party.invite = null; act("decline", 0, id); }
</script>

{#if inv}
  <div class="pty-card pty-top" role="alertdialog" aria-label="Invite to watch together">
    <b>{inv.by} invites you</b>
    <span>{inv.title}{withWhom(inv) ? " · " + withWhom(inv) : ""}{busyNow ? " · you'll leave your party" : ""}</span>
    <div class="pty-btns">
      <button onclick={decline}>Not now</button>
      {#if party.tv}<button onclick={() => join(false)}>On my TV</button>{/if}
      <button class="pty-yes" onclick={() => join(true)}>{busyNow ? "Leave and join" : "Here"}</button>
    </div>
  </div>
{:else if back}
  <div class="pty-card pty-top" role="alertdialog" aria-label="Your party is still on">
    <b>Your party is still on</b>
    <span>{back.title} · {clock(partyPos(back))}{withWhom(back) ? " · " + withWhom(back) : ""}</span>
    <div class="pty-btns">
      <button onclick={() => (party.now ? act("leave") : (party.dismissed["left:" + party.left.id] = true))}>{party.now ? "Leave" : "Not now"}</button>
      {#if party.tv}<button onclick={() => rejoin(false)}>On my TV</button>{/if}
      <button class="pty-yes" onclick={() => rejoin(true)}>Rejoin</button>
    </div>
  </div>
{/if}

{#if party.picking}
  <div class="pty-scrim" role="presentation" onclick={() => (party.picking = null)}></div>
  <div class="pty-sheet" role="dialog" aria-label="Watch together">
    <i class="pty-grab"></i>
    <h3>{party.picking.inParty ? "Invite more" : "Watch together"}</h3>
    <p class="pty-sub">{party.picking.title}</p>
    <div class="pty-list">
      {#each people as x (x.id)}
        <button class="pty-who" class:off={!x.can} disabled={!x.can} onclick={() => (chosen[x.id] = !chosen[x.id])}>
          <span class="pty-av" style:background={hue(x.name)}>{x.name.slice(0, 1).toUpperCase()}</span>
          <span class="pty-grow"><b>{x.name}</b><small>{#if x.online && x.can}<i class="pty-dot"></i>{/if}{where(x)}</small></span>
          {#if x.can}<span class="pty-tick" class:on={chosen[x.id]}>{#if chosen[x.id]}<Icon name="check" />{/if}</span>{/if}
        </button>
      {:else}
        <p class="pty-sub">Nobody else is on this NAS yet.</p>
      {/each}
    </div>
    <button class="pty-main" disabled={!picked.length} onclick={() => invite(party.picking, picked)}>{picked.length ? `Invite ${picked.length}` : "Invite"}</button>
  </div>
{:else if lobby}
  <div class="pty-sheet pty-lobby" role="dialog" aria-label="Watch together">
    <h3>{lobby.title}</h3>
    <p class="pty-sub">Together · starts once everyone's in and loaded</p>
    <div class="pty-list">
      {#each lobby.people as x (x.id)}
        <div class="pty-who" class:off={!x.in && (x.no || x.expired)}>
          <span class="pty-av" style:background={hue(x.name)}>{x.name.slice(0, 1).toUpperCase()}</span>
          <span class="pty-grow"><b>{x.id === party.me ? "You" : x.name}</b></span>
          <span class="pty-st" class:ok={x.in && !x.dropped} class:warn={x.expired}>{partyStatus(x)}</span>
        </div>
      {/each}
    </div>
    <div class="pty-row">
      <button class="pty-main" disabled={!ready} onclick={() => act("start", 0)}>Start</button>
      <button onclick={() => (party.picking = { path: lobby.path, title: lobby.title, inParty: true })}>Invite more</button>
      {#if expired.length}<button onclick={() => act("invite", 0, "", { to: expired })}>Invite again</button>{/if}
      <button onclick={() => act("leave")}>Leave</button>
    </div>
  </div>
{/if}

<style>
  .pty-card { position: fixed; z-index: 56; left: 50%; transform: translateX(-50%); width: min(420px, calc(100% - 24px)); display: flex; flex-direction: column; gap: 3px;
    padding: 14px 14px 12px 16px; border-radius: 22px; background: rgba(30, 30, 34, .96); -webkit-backdrop-filter: var(--blur); backdrop-filter: var(--blur);
    box-shadow: inset 0 0 0 .5px var(--glass-edge), 0 12px 40px rgba(0, 0, 0, .5); animation: pty-drop .42s var(--spring); }
  .pty-top { top: calc(env(safe-area-inset-top) + 10px); }
  @keyframes pty-drop { from { opacity: 0; transform: translate(-50%, -16px); } }
  .pty-card b { font-size: 15px; font-weight: 650; }
  .pty-card span { font-size: 13px; color: var(--dim); white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .pty-btns { display: flex; gap: 6px; margin-top: 10px; }
  .pty-btns button { flex: 1; height: 36px; white-space: nowrap; }
  button { height: 36px; padding: 0 14px; border-radius: 999px; border: 0; font: inherit; font-size: 14px; font-weight: 600; color: var(--text, #fff); background: rgba(255, 255, 255, .12); cursor: pointer; }
  button:disabled { opacity: .45; cursor: default; }
  .pty-yes, .pty-main { background: #fff; color: #000; }
  .pty-scrim { position: fixed; inset: 0; z-index: 57; background: rgba(0, 0, 0, .45); animation: pty-fade .25s; }
  @keyframes pty-fade { from { opacity: 0; } }
  .pty-sheet { position: fixed; z-index: 58; left: 50%; bottom: 0; transform: translateX(-50%); width: min(520px, 100%); max-height: 80vh; display: flex; flex-direction: column;
    padding: 10px 18px calc(env(safe-area-inset-bottom) + 16px); border-radius: 24px 24px 0 0; background: rgba(30, 30, 34, .97); -webkit-backdrop-filter: var(--blur); backdrop-filter: var(--blur);
    box-shadow: inset 0 .5px 0 var(--glass-edge), 0 -12px 40px rgba(0, 0, 0, .5); animation: pty-up .42s var(--spring); }
  .pty-lobby { bottom: calc(var(--dock, 0px) + 8px); width: min(520px, calc(100% - 16px)); border-radius: 24px; padding-top: 16px; padding-bottom: 14px; z-index: 54; }
  @keyframes pty-up { from { opacity: 0; transform: translate(-50%, 30px); } }
  .pty-grab { width: 36px; height: 4px; border-radius: 2px; background: rgba(255, 255, 255, .25); margin: 0 auto 10px; flex: none; }
  h3 { font-size: 18px; font-weight: 700; margin: 0; }
  .pty-sub { font-size: 13px; color: var(--dim); margin: 2px 0 8px; }
  .pty-list { overflow-y: auto; margin: 0 -6px; }
  .pty-who { width: 100%; height: auto; display: flex; align-items: center; gap: 12px; padding: 9px 6px; border-radius: 12px; background: none; text-align: left; font-weight: 400; }
  .pty-who + .pty-who { box-shadow: 0 -.5px 0 rgba(255, 255, 255, .08); }
  .pty-who.off { opacity: .5; }
  .pty-who b { display: block; font-size: 15px; font-weight: 600; }
  .pty-who small { font-size: 12.5px; color: var(--dim); }
  .pty-grow { flex: 1; min-width: 0; }
  .pty-av { width: 32px; height: 32px; flex: none; border-radius: 50%; display: grid; place-items: center; font-weight: 800; font-size: 13px; color: #fff; }
  .pty-dot { display: inline-block; width: 7px; height: 7px; border-radius: 50%; background: #30d158; margin-right: 5px; }
  .pty-tick { width: 22px; height: 22px; border-radius: 50%; flex: none; display: grid; place-items: center; box-shadow: inset 0 0 0 1.5px rgba(255, 255, 255, .45); }
  .pty-tick.on { background: #fff; color: #000; box-shadow: none; }
  .pty-tick :global(svg) { width: 14px; height: 14px; stroke-width: 2.6; }
  .pty-st { font-size: 12px; padding: 3px 8px; border-radius: 6px; background: rgba(255, 255, 255, .1); color: var(--dim); white-space: nowrap; }
  .pty-st.ok { background: rgba(48, 209, 88, .15); color: #30d158; }
  .pty-st.warn { background: rgba(255, 214, 10, .15); color: #ffd60a; }
  .pty-main { margin-top: 12px; height: 42px; font-size: 15px; flex: none; }
  .pty-row { display: flex; gap: 6px; flex-wrap: wrap; margin-top: 12px; }
  .pty-row button { flex: 1; white-space: nowrap; }
  .pty-row .pty-main { margin: 0; height: 36px; font-size: 14px; }
</style>
