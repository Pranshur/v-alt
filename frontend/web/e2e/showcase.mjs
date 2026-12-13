// Screens for the README: V-alt with a made-up home's worth of things in it (films with drawn posters, photos drawn
// on the spot, documents, lights), photographed in a phone-sized browser and composed into docs/images.
// Nothing in it is real: every title, poster and photo is made up here. Usage: node e2e/showcase.mjs  (from
// frontend/web, after `npx vite build`; needs Chrome and Go). OUT sets where the images go.
import { spawn, execFileSync } from "node:child_process";
import { createServer } from "node:http";
import { mkdtempSync, mkdirSync, writeFileSync, readFileSync, existsSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve, dirname } from "node:path";
import { fileURLToPath } from "node:url";

const here = dirname(fileURLToPath(import.meta.url));
const app = resolve(here, "../../../backend");
const OUT = resolve(process.env.OUT || resolve(here, "../../../docs/images"));
const CHROME = [process.env.CHROME, "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "/usr/bin/google-chrome",
  "/usr/bin/chromium", "/usr/bin/chromium-browser"].find((p) => p && existsSync(p));
if (!CHROME) throw new Error("Chrome not found: set CHROME to its path.");
const work = mkdtempSync(join(tmpdir(), "valt-showcase-"));
const raw = join(work, "raw");
mkdirSync(raw, { recursive: true });
mkdirSync(OUT, { recursive: true });
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

/* ---------- Made-up films and series, with posters drawn here ---------- */

const FILMS = [
  ["Lanternfall", 2025, 8.1, "sun", [28, 12], "When the last lighthouse keeper on a drowned coast goes missing, his daughter keeps the light burning for a ship that should not exist."],
  ["Glass Harbour", 2024, 7.6, "rings", [200, 230], "A harbour pilot guides ships through fog that remembers every vessel it has ever swallowed."],
  ["Orbit Part Two", 2024, 8.2, "planet", [24, 340], "A courier on a slow ship to the outer moons finds the cargo she carries is still awake."],
  ["Saltwind", 2023, 7.2, "waves", [190, 160], "Two sisters sail their late father's boat home along a coast he never let them see."],
  ["Quietwork", 2025, 7.9, "grid", [265, 300], "In a city where every sound is taxed, a piano tuner discovers a silence worth stealing."],
  ["The Long Static", 2022, 7.4, "bars", [340, 20], "A night-shift radio host starts receiving calls from listeners who haven't been born yet."],
  ["Velvet Meridian", 2024, 7.0, "arch", [300, 330], "A watchmaker is hired to stop time for exactly one hour, and is not told why."],
  ["Kestrel Nine", 2023, 7.7, "peaks", [210, 30], "The ninth expedition to the mountain finds the first eight camps still lit."],
  ["Halflight", 2025, 8.0, "moon", [230, 260], "A girl who can only see in moonlight becomes the town's only witness."],
  ["Cinder Atlas", 2021, 6.9, "dunes", [18, 40], "A cartographer maps a desert that rearranges itself every night."],
];
const SERIES = [
  ["Driftline", 2024, 8.4, "waves", [195, 225], "Salvage divers on a flooded continent find a city that is still keeping its lights on.", 2, 8],
  ["Hollow", 2023, 8.3, "arch", [140, 180], "A town under a dam keeps the same clocks running a minute behind, and nobody remembers why.", 1, 6],
  ["Copper Coast", 2025, 7.8, "sun", [16, 350], "Three families, one fishing town, and the summer the copper mine reopened.", 1, 8],
  ["Ninefold", 2022, 8.6, "rings", [280, 200], "Nine strangers wake on a train that loops through the same nine stations.", 2, 10],
];
const slug = (t) => t.toLowerCase().replace(/[^a-z0-9]+/g, "-");
const ALL = [...FILMS.map((f, i) => ({ kind: "movie", id: 7000 + i, t: f })), ...SERIES.map((s, i) => ({ kind: "tv", id: 8000 + i, t: s }))];

// A poster or backdrop for a title: a gradient and one bold shape.
function art(name, wide) {
  const e = ALL.find((x) => slug(x.t[0]) === name);
  const [title, year, , motif, [h1, h2]] = e ? e.t : ["V-alt", 2026, 0, "sun", [210, 260]];
  const [w, h] = wide ? [1280, 720] : [500, 750];
  const cx = w / 2, cy = wide ? h * 0.46 : h * 0.4, r = Math.min(w, h) * 0.26;
  const c1 = `hsl(${h1},70%,58%)`, c2 = `hsl(${h2},65%,30%)`, deep = `hsl(${h2},55%,7%)`, glow = `hsl(${h1},90%,72%)`;
  const lines = (n, f) => Array.from({ length: n }, (_, i) => f(i)).join("");
  const shapes = {
    sun: `<circle cx="${cx}" cy="${cy}" r="${r}" fill="url(#s)"/>${lines(7, (i) => `<rect x="0" y="${cy + r * 0.15 + i * r * 0.13}" width="${w}" height="${3 + i * 2}" fill="${deep}"/>`)}`,
    rings: lines(6, (i) => `<ellipse cx="${cx}" cy="${cy}" rx="${r * (0.5 + i * 0.32)}" ry="${r * (0.16 + i * 0.1)}" fill="none" stroke="${glow}" stroke-opacity="${0.85 - i * 0.12}" stroke-width="2"/>`) + `<circle cx="${cx}" cy="${cy}" r="${r * 0.42}" fill="url(#s)"/>`,
    planet: `<circle cx="${cx}" cy="${cy}" r="${r * 1.05}" fill="url(#s)"/><ellipse cx="${cx}" cy="${cy}" rx="${r * 1.75}" ry="${r * 0.32}" fill="none" stroke="${glow}" stroke-width="5" transform="rotate(-14 ${cx} ${cy})"/><circle cx="${cx + r * 1.6}" cy="${cy - r * 1.1}" r="${r * 0.09}" fill="${glow}"/>`,
    waves: lines(9, (i) => { const y = cy - r * 0.6 + i * r * 0.22; return `<path d="M0 ${y} ${lines(9, (k) => `Q ${k * w / 8 + w / 16} ${y + (k % 2 ? -1 : 1) * r * 0.16} ${(k + 1) * w / 8} ${y}`)}" fill="none" stroke="${glow}" stroke-opacity="${0.2 + i * 0.08}" stroke-width="${1.5 + i * 0.4}"/>`; }),
    grid: `<circle cx="${cx}" cy="${cy - r * 0.2}" r="${r * 0.7}" fill="url(#s)"/>${lines(12, (i) => `<line x1="${cx}" y1="${cy + r * 0.5}" x2="${(i - 5.5) * w / 4 + cx}" y2="${h}" stroke="${glow}" stroke-opacity=".45"/>`)}${lines(8, (i) => `<line x1="0" x2="${w}" y1="${cy + r * 0.5 + i * i * 6}" y2="${cy + r * 0.5 + i * i * 6}" stroke="${glow}" stroke-opacity=".45"/>`)}`,
    bars: lines(13, (i) => { const bh = r * (0.3 + Math.abs(Math.sin(i * 1.7)) * 1.5); return `<rect x="${cx - r * 1.3 + i * r * 0.2}" y="${cy - bh / 2}" width="${r * 0.1}" height="${bh}" rx="${r * 0.05}" fill="${glow}" fill-opacity="${0.5 + (i % 3) * 0.2}"/>`; }),
    arch: `<path d="M${cx - r} ${cy + r * 1.2} V${cy} A${r} ${r} 0 0 1 ${cx + r} ${cy} V${cy + r * 1.2} Z" fill="url(#s)"/><path d="M${cx - r * 1.35} ${cy + r * 1.2} V${cy} A${r * 1.35} ${r * 1.35} 0 0 1 ${cx + r * 1.35} ${cy} V${cy + r * 1.2}" fill="none" stroke="${glow}" stroke-opacity=".5" stroke-width="2"/>`,
    peaks: `<circle cx="${cx + r * 0.6}" cy="${cy - r * 0.7}" r="${r * 0.35}" fill="${glow}" fill-opacity=".9"/>${[0.2, 0.55, 0.9].map((k, i) => `<path d="M0 ${h} L0 ${cy + r * k} L${w * 0.25} ${cy - r * (0.6 - k)} L${w * 0.45} ${cy + r * (0.3 + k * 0.4)} L${w * 0.68} ${cy - r * (0.9 - k)} L${w} ${cy + r * k} L${w} ${h} Z" fill="hsl(${h2},45%,${28 - i * 9}%)"/>`).join("")}`,
    moon: `<circle cx="${cx}" cy="${cy}" r="${r}" fill="url(#s)"/><circle cx="${cx + r * 0.42}" cy="${cy - r * 0.18}" r="${r * 0.9}" fill="${deep}"/>${lines(40, (i) => `<circle cx="${(i * 97) % w}" cy="${(i * 53) % (h * 0.7)}" r="${i % 5 ? 1 : 1.8}" fill="#fff" fill-opacity="${0.3 + (i % 4) * 0.15}"/>`)}`,
    dunes: `<circle cx="${cx}" cy="${cy - r * 0.3}" r="${r * 0.6}" fill="url(#s)"/>${[0, 1, 2].map((i) => `<path d="M0 ${cy + r * (0.3 + i * 0.4)} C ${w * 0.3} ${cy + r * (i * 0.4 - 0.2)}, ${w * 0.6} ${cy + r * (0.8 + i * 0.4)}, ${w} ${cy + r * (0.2 + i * 0.4)} L${w} ${h} L0 ${h} Z" fill="hsl(${h1},${55 - i * 10}%,${32 - i * 9}%)"/>`).join("")}`,
  };
  // No words on the art: the app shows each title beside it, and the phone's title page puts its own over it.
  const text = "";
  return `<svg xmlns="http://www.w3.org/2000/svg" width="${w}" height="${h}" viewBox="0 0 ${w} ${h}"><defs>`
    + `<linearGradient id="g" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="${c2}"/><stop offset=".75" stop-color="${deep}"/></linearGradient>`
    + `<radialGradient id="s"><stop offset="0" stop-color="${glow}"/><stop offset="1" stop-color="${c1}"/></radialGradient>`
    + `<radialGradient id="v" cx=".5" cy=".4" r=".8"><stop offset=".55" stop-color="#000" stop-opacity="0"/><stop offset="1" stop-color="#000" stop-opacity=".55"/></radialGradient>`
    + `</defs><rect width="${w}" height="${h}" fill="url(#g)"/>${shapes[motif]}<rect width="${w}" height="${h}" fill="url(#v)"/>${text}</svg>`;
}

/* ---------- A made-up home's files ---------- */

const root = join(work, "root"), state = join(work, "state");
for (const d of ["Documents/Home", "Documents/Travel", "Music/Late Night", "Projects/Garden shed", "Projects/Website", "Backups"]) mkdirSync(join(root, d), { recursive: true });
const pdf = (lines) => {
  const objs = ["<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
    "<< /Type /Page /Parent 2 0 R /MediaBox [0 0 420 595] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>", null,
    "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>"];
  const stream = "BT /F1 22 Tf 40 520 Td (" + lines[0] + ") Tj /F1 11 Tf " + lines.slice(1).map((l) => `0 -22 Td (${l}) Tj`).join(" ") + " ET";
  objs[3] = `<< /Length ${stream.length} >>\nstream\n${stream}\nendstream`;
  let s = "%PDF-1.4\n";
  const offs = [];
  objs.forEach((o, i) => { offs.push(s.length); s += `${i + 1} 0 obj\n${o}\nendobj\n`; });
  const x = s.length;
  s += `xref\n0 ${objs.length + 1}\n0000000000 65535 f \n` + offs.map((o) => String(o).padStart(10, "0") + " 00000 n \n").join("");
  return s + `trailer\n<< /Size ${objs.length + 1} /Root 1 0 R >>\nstartxref\n${x}\n%%EOF\n`;
};
writeFileSync(join(root, "Documents/Home/Lease 2026.pdf"), pdf(["Lease agreement", "Flat 4, Example Road", "Term: 12 months"]));
writeFileSync(join(root, "Documents/Home/Boiler manual.pdf"), pdf(["Boiler manual", "Model X-200", "Service every 12 months"]));
writeFileSync(join(root, "Documents/Travel/Lisbon itinerary.pdf"), pdf(["Lisbon, 4 days", "Day 1: Alfama, Day 2: Belem", "Day 3: Sintra"]));
writeFileSync(join(root, "Documents/Recipes.md"), "# Recipes\n\n## Sunday dal\n\nRed lentils, cumin, garlic, lemon.\n");
writeFileSync(join(root, "Documents/Wi-Fi for guests.txt"), "Network: Example-Guest\n");
writeFileSync(join(root, "Projects/Garden shed/Plan.pdf"), pdf(["Garden shed", "2.4 m x 1.8 m", "Larch cladding"]));
writeFileSync(join(root, "Projects/Website/index.html"), "<h1>Hello</h1>\n");
writeFileSync(join(root, "Backups/phone-contacts.vcf"), "BEGIN:VCARD\nFN:Example\nEND:VCARD\n");
for (const [i, n] of ["Night drive", "Slow rain", "Blue hour"].entries()) writeFileSync(join(root, `Music/Late Night/0${i + 1} ${n}.mp3`), Buffer.alloc(2048));
mkdirSync(join(root, ".nas_movies"), { recursive: true });
for (const [t, y] of FILMS) {
  mkdirSync(join(root, `.nas_movies/${t} (${y})`), { recursive: true });
  writeFileSync(join(root, `.nas_movies/${t} (${y})/${t.replace(/ /g, ".")}.${y}.1080p.WEB-DL.mkv`), "film");
}
for (const [t, , , , , , seasons, eps] of SERIES) {
  for (let s = 1; s <= seasons; s++) {
    mkdirSync(join(root, `.nas_tvshows/${t}/Season ${s}`), { recursive: true });
    for (let e = 1; e <= eps; e++) writeFileSync(join(root, `.nas_tvshows/${t}/Season ${s}/${t.replace(/ /g, ".")}.S0${s}E${String(e).padStart(2, "0")}.1080p.mkv`), "ep");
  }
}
mkdirSync(state, { recursive: true });
writeFileSync(join(state, "tmdb.json"), JSON.stringify({ key: "showcase" }));
const nowS = Math.floor(Date.now() / 1000);
writeFileSync(join(state, "health.json"), JSON.stringify({
  collectedAt: nowS - 40, uptimeSec: 1209600,
  drive: { state: "ok", model: "USB drive", total: 2000398934016, free: 1214398934016, tempC: 38, peakTempC: 41, hours: 2104, reallocated: 0, pending: 0, uncorrectable: 0, cableErrors: 0, smartPassed: true, lastTest: "Completed without error", ioErrors: 0, readOnly: false, asleep: false },
  sdTotal: 63000000000, sdFree: 51000000000, sdReadOnly: false,
  power: { lowNow: false, slowedNow: false, lowSinceBoot: false, dips: 0 },
  cpuTempC: 44.1, load1: 0.3, cpuPct: 9.2, ioWaitPct: 1.1, memTotal: 1016000000, memAvail: 702000000,
  services: [{ name: "vault", label: "V-alt app", state: "active" }, { name: "tailscaled", label: "Remote access", state: "active" }, { name: "vault-home", label: "Home", state: "active" }],
  tailOnline: true, keyExpiry: "2027-06-01T10:00:00Z", backup: { state: "not-set-up" }, alerts: [],
  history: Array.from({ length: 288 }, (_, i) => ({ t: nowS - (288 - i) * 300, temp: 36 + Math.round(4 * Math.sin(i / 30) + 2 * Math.sin(i / 7)) })),
}));

/* ---------- The house: lights and an AC, answered here ---------- */

const lights = [["Living room", "#ffb35c", 72], ["Desk strip", "#5e7bff", 55], ["Bedroom", "#ff7a8a", 30], ["Kitchen", "#ffe2b8", 90]];
createServer((req, res) => {
  req.resume();
  res.writeHead(200, { "Content-Type": "application/json" });
  if (req.url === "/api/home") {
    return res.end(JSON.stringify({
      lights: lights.map(([name], i) => ({ id: "l" + i, name, ip: `10.0.0.${20 + i}`, mac: "aa" + i, model: "AK001" })),
      states: lights.map(([, rgb, b], i) => ({ on: i !== 3, rgb, model: 163, reachable: true, brightness: b })),
      remotes: [{ id: "r1", name: "Remote", model: "RM mini 3" }], buttons: [], schedules: [], saved: [],
      acs: [{ id: "a1", name: "Bedroom AC", remote: "r1", modes: ["cool", "heat"], fans: ["auto", "low", "high"], swings: [], min: 16, max: 30, learned: ["cool/auto/23", "off"], workedOut: true, state: { power: true, mode: "cool", fan: "auto", temp: 23, swing: "" } }],
    }));
  }
  if (req.url.startsWith("/api/home/light")) return res.end(JSON.stringify({ on: true, rgb: lights[0][1], model: 163, reachable: true, brightness: lights[0][2] }));
  res.end(JSON.stringify({ ok: true }));
}).listen(8095, "127.0.0.1");

/* ---------- V-alt and Chrome ---------- */

const bin = join(work, "vault");
execFileSync(process.env.GO || "go", ["build", "-o", bin, "."], { cwd: app });
const PORT = 8133, BASE = `http://127.0.0.1:${PORT}/`;
const started = [];
const chrome = spawn(CHROME, ["--headless", "--disable-gpu", "--no-first-run", "--use-mock-keychain", "--hide-scrollbars", "--force-color-profile=srgb",
  `--user-data-dir=${join(work, "chrome")}`, "--remote-debugging-port=9455", "--remote-allow-origins=*", "about:blank"], { stdio: "ignore" });
started.push(chrome);
process.on("exit", () => { for (const p of started) p.kill(); });
for (let i = 0; i < 60; i++) { try { await fetch("http://127.0.0.1:9455/json/version"); break; } catch { await sleep(250); } }
const target = await (await fetch("http://127.0.0.1:9455/json/new?about:blank", { method: "PUT" })).json();
const ws = new WebSocket(target.webSocketDebuggerUrl);
await new Promise((r) => (ws.onopen = r));
let id = 0;
const wait = new Map();
ws.onmessage = (m) => {
  const d = JSON.parse(m.data);
  if (d.id && wait.has(d.id)) { wait.get(d.id)(d); wait.delete(d.id); }
  if (d.method === "Fetch.requestPaused") filmDatabase(d.params);
};
const cdp = (method, params = {}) => new Promise((r) => { const i = ++id; wait.set(i, r); ws.send(JSON.stringify({ id: i, method, params })); });
const ev = async (expr) => {
  const r = await Promise.race([cdp("Runtime.evaluate", { expression: expr, awaitPromise: true, returnByValue: true }),
    sleep(60000).then(() => { throw new Error("the page stopped answering: " + expr.slice(0, 80)); })]);
  if (r.result?.exceptionDetails) throw new Error(expr.slice(0, 120) + " => " + (r.result.exceptionDetails.exception?.description || r.result.exceptionDetails.text));
  return r.result?.result?.value;
};
const until = async (expr, what, ms = 10000) => {
  const t = Date.now();
  while (Date.now() - t < ms) { try { if (await ev(expr)) return; } catch { /* mid-navigation */ } await sleep(60); }
  throw new Error("timed out waiting for: " + what);
};
const q = JSON.stringify;
// For things that make a screen nicer but may not come (a folder's mosaic): waited for a while, then gone without.
const maybe = (expr, ms = 6000) => until(expr, "", ms).catch(() => {});
// Waits for what's moving to land; endless animations (a light's glow) aren't waited for.
const settle = () => ev("Promise.all(document.getAnimations().filter((a) => a.effect?.getTiming().iterations !== Infinity).map((a) => a.finished.catch(() => {})))");
const shot = async (name) => { await settle(); await sleep(500); const r = await cdp("Page.captureScreenshot", { format: "png" }); writeFileSync(join(raw, name + ".png"), Buffer.from(r.result.data, "base64")); console.log("shot", name); };
const phone = () => cdp("Emulation.setDeviceMetricsOverride", { width: 393, height: 852, deviceScaleFactor: 3, mobile: true });
const desktop = () => cdp("Emulation.setDeviceMetricsOverride", { width: 1440, height: 900, deviceScaleFactor: 2, mobile: false });
await cdp("Page.enable"); await cdp("Runtime.enable");

// The film database, answered here with the titles above.
function filmDatabase(p) {
  const u = new URL(p.request.url);
  let type = "application/json", body;
  const find = (q) => ALL.find((x) => slug(x.t[0]) === slug(q || ""));
  const tmdb = (x) => {
    const [title, year, vote, , , overview] = x.t;
    const n = slug(title);
    return { id: x.id, media_type: x.kind, [x.kind === "movie" ? "title" : "name"]: title, [x.kind === "movie" ? "release_date" : "first_air_date"]: `${year}-05-14`,
      vote_average: vote, overview, poster_path: `/${n}.svg`, backdrop_path: `/${n}-b.svg`, genre_ids: [18, 878], original_language: "en" };
  };
  if (u.pathname.endsWith("/api/suggest-key")) body = q({ key: "showcase" });
  else if (u.host === "api.themoviedb.org" && u.pathname.includes("/search/")) {
    const hit = find(u.searchParams.get("query"));
    body = q({ results: hit ? [tmdb(hit)] : [] });
  } else if (u.host === "api.themoviedb.org" && /trending|popular|top_rated|recommendations|similar|discover/.test(u.pathname)) {
    body = q({ results: ALL.slice().reverse().map(tmdb) });
  } else if (u.host === "api.themoviedb.org" && /\/(movie|tv)\/(\d+)\/season\/(\d+)$/.test(u.pathname)) {
    const [, , tid, sn] = u.pathname.match(/\/(movie|tv)\/(\d+)\/season\/(\d+)$/);
    const x = ALL.find((a) => a.id === +tid);
    const names = ["Low Water", "The Keeper", "Lights Below", "Undertow", "A Minute Behind", "Salt Roads", "Static", "Northern Glass", "The Ninth Station", "Home Tide"];
    body = q({ episodes: Array.from({ length: x?.t[7] || 8 }, (_, k) => ({ episode_number: k + 1, season_number: +sn, name: names[(k + +sn) % names.length], air_date: `${x?.t[1] || 2024}-0${1 + (k % 8)}-10`, runtime: 52, overview: "" })) });
  } else if (u.host === "api.themoviedb.org" && /\/(movie|tv)\/(\d+)$/.test(u.pathname)) {
    const x = ALL.find((a) => a.id === +u.pathname.split("/").pop());
    const base = x ? tmdb(x) : {};
    body = q({ ...base, runtime: 112 + (x?.id % 7) * 6, genres: [{ id: 18, name: "Drama" }, { id: 878, name: "Science Fiction" }], tagline: "",
      seasons: x?.kind === "tv" ? Array.from({ length: x.t[6] }, (_, k) => ({ season_number: k + 1, name: `Season ${k + 1}`, episode_count: x.t[7] })) : undefined,
      credits: { cast: [] }, videos: { results: [] } });
  } else if (u.host === "api.themoviedb.org") body = q({ results: [], episodes: [], cast: [] });
  else { type = "image/svg+xml"; const n = u.pathname.split("/").pop().replace(".svg", ""); body = art(n.replace(/-b$/, ""), n.endsWith("-b")); }
  ws.send(JSON.stringify({ id: ++id, method: "Fetch.fulfillRequest", params: { requestId: p.requestId, responseCode: 200,
    responseHeaders: [{ name: "Content-Type", value: type }, { name: "Access-Control-Allow-Origin", value: "*" }], body: Buffer.from(body).toString("base64") } }));
}

/* ---------- Photos, drawn in the browser: skies, mountains, sea, dunes, aurora ---------- */

await cdp("Page.navigate", { url: "about:blank" }); await sleep(300);
const SCENES = [
  ["dusk-peaks", "2026-10-18"], ["sea-dawn", "2026-10-18"], ["aurora", "2026-10-17"], ["mist-lake", "2026-10-17"], ["dunes", "2026-10-16"], ["sea-dusk", "2026-10-16"],
  ["alpine", "2026-08-09"], ["mist-lake", "2026-08-09"], ["dusk-peaks", "2026-08-08"], ["sea-dawn", "2026-08-08"], ["night-stars", "2026-08-07"], ["dunes", "2026-08-07"],
  ["sea-dusk", "2026-06-21"], ["alpine", "2026-06-21"], ["aurora", "2026-06-20"], ["dusk-peaks", "2026-06-20"], ["mist-lake", "2026-06-19"], ["night-stars", "2026-06-19"],
  ["dunes", "2026-03-02"], ["sea-dawn", "2026-03-02"], ["alpine", "2026-03-01"], ["sea-dusk", "2026-03-01"], ["dusk-peaks", "2026-02-28"], ["aurora", "2026-02-27"],
];
const drawn = await ev(`(async () => {
  const out = [];
  const R = (s) => () => (s = (s * 16807) % 2147483647) / 2147483647;
  const ridge = (rnd, w, base, amp, rough) => { let pts = [[0, base], [w, base]];
    for (let d = 0; d < 8; d++) { const next = []; for (let i = 0; i < pts.length - 1; i++) { const [x1, y1] = pts[i], [x2, y2] = pts[i + 1];
      next.push(pts[i], [(x1 + x2) / 2, (y1 + y2) / 2 + (rnd() - 0.5) * amp * Math.pow(rough, d)]); } next.push(pts[pts.length - 1]); pts = next; }
    return pts; };
  const PAL = {
    "dusk-peaks": { sky: ["#1b1f4b", "#a8486a", "#ffb067"], sun: "#ffd29a", hills: ["#5a3a63", "#3a2748", "#22162d", "#120b19"] },
    "sea-dawn": { sky: ["#3d6fa8", "#f4a6a0", "#ffe0b5"], sun: "#fff1d6", sea: ["#b88d9c", "#2f4b74"], hills: ["#6e6a8c"] },
    "sea-dusk": { sky: ["#10173a", "#d24d57", "#ffb24d"], sun: "#ffdf9e", sea: ["#c46a4a", "#1b1d3a"], hills: [] },
    "aurora": { sky: ["#020615", "#06203a", "#0c3a4a"], aurora: true, hills: ["#0a1a24", "#050c12"], stars: true },
    "mist-lake": { sky: ["#7f9cb8", "#c9d7e2", "#eef2f4"], hills: ["#9fb2c4", "#7b90a5", "#4f6578"], lake: true, mist: true },
    "dunes": { sky: ["#f6b36b", "#ffd9a0", "#fff0d4"], sun: "#fffaf0", dunes: ["#e3924d", "#c9733a", "#a4552a", "#7a3b1d"] },
    "alpine": { sky: ["#2f6fb8", "#7fb3e6", "#d8ecfb"], hills: ["#e9f1f8", "#8aa4bd", "#3f5b49", "#22362a"], snow: true },
    "night-stars": { sky: ["#01020a", "#0b1030", "#2a2058"], stars: true, milky: true, hills: ["#0d0b1e", "#05040c"] },
  };
  for (const [k, [kind, day]] of ${q(SCENES)}.entries()) {
    const portrait = k % 5 === 3, W = portrait ? 1200 : 1800, H = portrait ? 1800 : 1200;
    const c = new OffscreenCanvas(W, H), g = c.getContext("2d"), rnd = R(k * 7919 + 13), P = PAL[kind];
    const hz = H * (kind === "dunes" ? 0.55 : 0.6);
    const sky = g.createLinearGradient(0, 0, 0, hz); P.sky.forEach((col, i) => sky.addColorStop(i / (P.sky.length - 1), col));
    g.fillStyle = sky; g.fillRect(0, 0, W, H);
    if (P.stars) for (let i = 0; i < 900; i++) { g.fillStyle = "rgba(255,255,255," + (0.2 + rnd() * 0.8) + ")"; const r = rnd() * 1.6; g.beginPath(); g.arc(rnd() * W, rnd() * hz, r, 0, 7); g.fill(); }
    if (P.milky) { g.save(); g.translate(W * 0.5, hz * 0.45); g.rotate(-0.5); const m = g.createRadialGradient(0, 0, 10, 0, 0, W * 0.6); m.addColorStop(0, "rgba(200,190,255,.35)"); m.addColorStop(1, "rgba(200,190,255,0)"); g.fillStyle = m; g.scale(1, 0.22); g.beginPath(); g.arc(0, 0, W * 0.6, 0, 7); g.fill(); g.restore(); }
    if (P.aurora) for (let b = 0; b < 3; b++) for (let x = 0; x < W; x += 3) {
      const y = hz * (0.25 + 0.12 * b) + Math.sin(x / (180 + b * 60) + b) * 60 + Math.sin(x / 47) * 12;
      const a = g.createLinearGradient(0, y, 0, y + 260 + b * 60); a.addColorStop(0, "rgba(90,255,170,0)"); a.addColorStop(0.3, b === 1 ? "rgba(160,110,255,.22)" : "rgba(80,255,170,.22)"); a.addColorStop(1, "rgba(80,255,170,0)");
      g.fillStyle = a; g.fillRect(x, y, 3, 320 + b * 60); }
    if (P.sun) { const sx = W * (0.35 + rnd() * 0.3), sy = hz - H * 0.07; const s = g.createRadialGradient(sx, sy, 0, sx, sy, W * 0.4); s.addColorStop(0, P.sun); s.addColorStop(0.06, P.sun); s.addColorStop(0.07, "rgba(255,230,190,.45)"); s.addColorStop(1, "rgba(255,200,150,0)"); g.fillStyle = s; g.fillRect(0, 0, W, H); }
    (P.hills || []).forEach((col, i) => { const n = P.hills.length; const pts = ridge(rnd, W, hz - H * (0.18 - i * 0.06) * (P.lake ? 0.6 : 1), H * (0.32 - i * 0.05), 0.55);
      g.fillStyle = col; g.beginPath(); g.moveTo(0, H); pts.forEach(([x, y]) => g.lineTo(x, y)); g.lineTo(W, H); g.fill();
      if (P.snow && i === 0) { g.save(); g.clip(); const sn = g.createLinearGradient(0, hz - H * 0.4, 0, hz - H * 0.05); sn.addColorStop(0, "#ffffff"); sn.addColorStop(1, "rgba(255,255,255,0)"); g.fillStyle = sn; g.fillRect(0, 0, W, H); g.restore(); }
      if (P.mist) { const m = g.createLinearGradient(0, hz - H * 0.15, 0, hz + H * 0.05); m.addColorStop(0, "rgba(240,244,247,0)"); m.addColorStop(1, "rgba(240,244,247," + (0.55 - i * 0.1) + ")"); g.fillStyle = m; g.fillRect(0, hz - H * 0.3, W, H * 0.4); } });
    if (P.sea) { const s = g.createLinearGradient(0, hz, 0, H); s.addColorStop(0, P.sea[0]); s.addColorStop(1, P.sea[1]); g.fillStyle = s; g.fillRect(0, hz, W, H - hz);
      for (let i = 0; i < 260; i++) { const y = hz + Math.pow(rnd(), 1.8) * (H - hz); g.fillStyle = "rgba(255,240,220," + (0.05 + rnd() * 0.2) + ")"; g.fillRect(rnd() * W, y, 20 + rnd() * 160 * (y - hz) / (H - hz), 1 + (y - hz) / 300); } }
    if (P.lake) { g.save(); g.translate(0, hz * 2 + H * 0.02); g.scale(1, -1); g.globalAlpha = 0.55; g.drawImage(c, 0, 0, W, hz, 0, 0, W, hz); g.restore(); g.fillStyle = "rgba(60,80,100,.25)"; g.fillRect(0, hz + H * 0.01, W, H); }
    if (P.dunes) P.dunes.forEach((col, i) => { g.fillStyle = col; g.beginPath(); g.moveTo(0, H); const y0 = hz + i * H * 0.1; for (let x = 0; x <= W; x += 20) g.lineTo(x, y0 + Math.sin(x / (260 + i * 90) + i * 2 + rnd()) * H * 0.05); g.lineTo(W, H); g.fill(); });
    if (!P.sea && !P.lake && !P.dunes && P.hills?.length) { g.fillStyle = P.hills[P.hills.length - 1]; g.fillRect(0, H * 0.9, W, H); }
    const v = g.createRadialGradient(W / 2, H / 2, Math.min(W, H) * 0.35, W / 2, H / 2, Math.max(W, H) * 0.75); v.addColorStop(0, "rgba(0,0,0,0)"); v.addColorStop(1, "rgba(0,0,0,.35)"); g.fillStyle = v; g.fillRect(0, 0, W, H);
    const img = g.getImageData(0, 0, W, H), d = img.data; for (let i = 0; i < d.length; i += 4) { const n = (rnd() - 0.5) * 10; d[i] += n; d[i + 1] += n; d[i + 2] += n; } g.putImageData(img, 0, 0);
    const blob = await c.convertToBlob({ type: "image/png" }); // PNG: thumbnails of it need no JPEG tools
    const bytes = new Uint8Array(await blob.arrayBuffer()); let s = ""; for (let i = 0; i < bytes.length; i += 32768) s += String.fromCharCode(...bytes.subarray(i, i + 32768));
    out.push(btoa(s));
  }
  return out;
})()`);
const albums = { "2026-10": "Iceland", "2026-08": "Dolomites", "2026-06": "Summer", "2026-03": "Coast", "2026-02": "Coast" };
SCENES.forEach(([, day], k) => {
  const dir = join(root, "Photos", albums[day.slice(0, 7)]);
  mkdirSync(dir, { recursive: true });
  const hh = String(7 + (k % 12)).padStart(2, "0");
  writeFileSync(join(dir, `IMG_${day.replace(/-/g, "")}_${hh}${String(10 + k).padStart(2, "0")}21.png`), Buffer.from(drawn[k], "base64"));
});
// A few in other folders too, so each folder's card shows what's in it (dated January, below what the Gallery shows).
for (const [k, to] of [[3, "Music/Late Night/IMG_20260111_101500.png"], [6, "Projects/Garden shed/IMG_20260110_120000.png"], [1, "Documents/Travel/IMG_20260109_090000.png"], [10, "Backups/IMG_20260108_220000.png"]]) writeFileSync(join(root, to), Buffer.from(drawn[k], "base64"));
console.log("drew", drawn.length, "photos");

const server = spawn(bin, ["-dev", "-require-mount=false", "-root", root, "-state", state, "-addr", "127.0.0.1:" + PORT], { stdio: "ignore" });
started.push(server);
for (let i = 0; i < 60; i++) { try { await fetch(BASE); break; } catch { await sleep(250); } }
const post = (p, body) => fetch(BASE + p, { method: "POST", headers: { "Content-Type": "application/json", Origin: BASE.slice(0, -1), "X-Vault": "1" }, body: q(body) });
await cdp("Fetch.enable", { patterns: [{ urlPattern: "*api/suggest-key*" }, { urlPattern: "https://api.themoviedb.org/*" }, { urlPattern: "https://image.tmdb.org/*" }] });

/* ---------- The screens ---------- */

await phone();
await cdp("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 5 });
await cdp("Page.navigate", { url: BASE });
await until(`document.querySelectorAll('.fcard').length>=5`, "files");
await maybe(`document.querySelectorAll('.fcard img').length>=1`);
await sleep(2500); await shot("files");

await cdp("Page.navigate", { url: BASE + "#/photos" });
await until(`document.querySelectorAll('.gallery img, .tl img, img').length>=10`, "photos", 30000);
await sleep(3500); await shot("gallery");

// Something half watched, for Continue watching.
await post("api/progress", { path: `.nas_movies/Orbit Part Two (2024)/Orbit.Part.Two.2024.1080p.WEB-DL.mkv`, position: 2900, duration: 7400 });
await post("api/progress", { path: `.nas_tvshows/Driftline/Season 1/Driftline.S01E03.1080p.mkv`, position: 1200, duration: 3100 });
await cdp("Page.navigate", { url: BASE + "#/library/mine" });
await until(`document.querySelectorAll('.title-card img').length>=6`, "posters", 30000);
await sleep(3000); await shot("library");

await ev(`[...document.querySelectorAll('.title-card')].find(c=>/Lanternfall/.test(c.textContent))?.click()`);
await sleep(3500); await shot("title");

await cdp("Page.navigate", { url: BASE + "#/library/mine" }); await sleep(1500);
await ev(`[...document.querySelectorAll('.title-card')].find(c=>/Driftline/.test(c.textContent))?.click()`);
await sleep(3500); await shot("series");

await cdp("Page.navigate", { url: BASE + "#/home" });
await until(`/Living room/.test(document.body.textContent)`, "home");
await sleep(1500); await shot("home");
await ev(`[...document.querySelectorAll('.hm-tile')].find(t=>/Living room/.test(t.textContent))?.querySelector('.hm-hit')?.click()`);
await until(`!!document.querySelector('.lk-level')`, "light controls"); await sleep(1200); await shot("light");

await cdp("Page.navigate", { url: BASE + "#/home" }); await sleep(800);
await ev(`document.querySelector('.hm-nas')?.click()`);
await until(`!!document.querySelector('.dash-status')`, "NAS", 15000);
await sleep(1500); await shot("nas");

await cdp("Page.navigate", { url: BASE + "#/shared" }); await sleep(2500); await shot("shared");

await cdp("Emulation.setTouchEmulationEnabled", { enabled: false });
await desktop();
await cdp("Page.navigate", { url: BASE + "#/library/mine" });
await until(`document.querySelectorAll('.title-card img').length>=6`, "desktop posters", 30000);
await sleep(3000); await shot("desktop-library");
await cdp("Page.navigate", { url: BASE + "#/photos" }); await sleep(4000); await shot("desktop-gallery");
await cdp("Page.navigate", { url: BASE + "#/home" }); await sleep(800);
await ev(`document.querySelector('.hm-nas')?.click()`); await sleep(2500); await shot("desktop-nas");

console.log("raw screens in", raw);

/* ---------- Composed for the README: phones and a browser window on soft backgrounds ---------- */

const icon = resolve(here, "../public/icon-512.png");
const src = (n) => "file://" + join(raw, n + ".png");
const status = `<div class="sb"><span>9:41</span><span class="sbi"><svg width="17" height="11" viewBox="0 0 17 11"><rect x="0" y="7" width="3" height="4" rx="1" fill="#fff"/><rect x="4.5" y="5" width="3" height="6" rx="1" fill="#fff"/><rect x="9" y="2.5" width="3" height="8.5" rx="1" fill="#fff"/><rect x="13.5" y="0" width="3" height="11" rx="1" fill="#fff"/></svg><svg width="15" height="11" viewBox="0 0 15 11"><path d="M7.5 2.2c2.2 0 4.2.9 5.7 2.3l1.1-1.1A9.6 9.6 0 0 0 7.5.6 9.6 9.6 0 0 0 .7 3.4l1.1 1.1a8 8 0 0 1 5.7-2.3zm0 3.2c1.3 0 2.5.5 3.4 1.4l1.1-1.1a6.4 6.4 0 0 0-9 0l1.1 1.1c.9-.9 2.1-1.4 3.4-1.4zm0 3.2c.4 0 .8.2 1.1.5L7.5 10.2 6.4 9.1c.3-.3.7-.5 1.1-.5z" fill="#fff"/></svg><svg width="25" height="12" viewBox="0 0 25 12"><rect x=".5" y=".5" width="21" height="11" rx="3.5" fill="none" stroke="#fff" stroke-opacity=".4"/><rect x="2" y="2" width="16" height="8" rx="2" fill="#fff"/><rect x="22.5" y="4" width="1.5" height="4" rx=".75" fill="#fff" fill-opacity=".5"/></svg></span></div>`;
const phoneEl = (n, extra = "") => `<div class="phone" style="${extra}"><div class="screen">${status}<img src="${src(n)}"></div><i></i></div>`;
const page = (w, h, bg, body) => `<!doctype html><html><head><style>
  * { box-sizing: border-box; margin: 0; }
  html, body { width: ${w}px; height: ${h}px; overflow: hidden; }
  body { background: ${bg}; font-family: -apple-system, "SF Pro Display", "Helvetica Neue", Helvetica, sans-serif; color: #fff;
    display: flex; flex-direction: column; align-items: center; -webkit-font-smoothing: antialiased; }
  .row { display: flex; align-items: flex-start; justify-content: center; gap: 44px; }
  .phone { position: relative; width: 300px; aspect-ratio: 393 / 852; border-radius: 52px; padding: 10px; background: #0b0b0d;
    box-shadow: 0 0 0 2px #2a2a2e, 0 0 0 3px #0a0a0a, 0 40px 90px rgba(0,0,0,.6), 0 0 120px rgba(80,120,255,.12); flex: none; }
  .screen { width: 100%; height: 100%; border-radius: 42px; overflow: hidden; background: #000; display: flex; flex-direction: column; }
  .screen img { width: 100%; flex: 1; min-height: 0; display: block; object-fit: cover; object-position: top; }
  .sb { height: 44px; flex: none; display: flex; align-items: center; justify-content: space-between; padding: 6px 26px 0 30px;
    font: 600 14px -apple-system, "SF Pro Text", "Helvetica Neue", sans-serif; color: #fff; }
  .sbi { display: flex; gap: 5px; align-items: center; }
  .phone i { position: absolute; top: 21px; left: 50%; width: 92px; height: 27px; margin-left: -46px; border-radius: 14px; background: #000; }
  .browser { border-radius: 14px; overflow: hidden; background: #1c1c1e; box-shadow: 0 0 0 1px #333, 0 50px 120px rgba(0,0,0,.65); }
  .bar { height: 38px; display: flex; align-items: center; gap: 8px; padding: 0 16px; background: #26262a; }
  .bar b { width: 12px; height: 12px; border-radius: 50%; display: block; }
  .url { margin-left: 18px; flex: 1; max-width: 420px; height: 24px; border-radius: 7px; background: #1a1a1d; color: #8e8e93; font-size: 12px;
    display: flex; align-items: center; justify-content: center; }
  .browser img { display: block; width: 100%; }
</style></head><body>${body}</body></html>`;
const compose = async (name, w, h, html) => {
  const f = join(raw, "compose-" + name + ".html");
  writeFileSync(f, html);
  // 1.25x: 1600 px wide, sharp in the README's ~900 px column on a retina screen, without 2560 px PNGs to download.
  await cdp("Emulation.setDeviceMetricsOverride", { width: w, height: h, deviceScaleFactor: 1.25, mobile: false });
  await cdp("Page.navigate", { url: "file://" + f });
  await until(`[...document.images].every((i) => i.complete && i.naturalWidth)`, "images for " + name);
  await sleep(400);
  const r = await cdp("Page.captureScreenshot", { format: "jpeg", quality: 80 }); // a JPEG is ~6x smaller than the PNG
  writeFileSync(join(OUT, name + ".jpg"), Buffer.from(r.result.data, "base64"));
  console.log("composed", name);
};
const glow = (a, b) => `radial-gradient(1100px 620px at 50% 0%, ${a}, transparent 70%), radial-gradient(900px 500px at 50% 110%, ${b}, transparent 70%), #000`;

await compose("hero", 1280, 760, page(1280, 760, glow("rgba(64,96,255,.38)", "rgba(255,120,40,.16)"), `
  <div style="display:flex;align-items:center;gap:18px;margin-top:58px"><img src="file://${icon}" style="width:64px;height:64px;border-radius:15px">
    <span style="font-size:58px;font-weight:700;letter-spacing:-1.5px">V-alt</span></div>
  <p style="margin-top:12px;font-size:23px;color:#a1a1a6;letter-spacing:-.2px">Your own cloud, on a Raspberry Pi. Files, photos, films and your home, in one app.</p>
  <div class="row" style="margin-top:50px;align-items:flex-start">
    ${phoneEl("photos-shot", "transform:translateY(60px) scale(.92)")}${phoneEl("library")}${phoneEl("home", "transform:translateY(60px) scale(.92)")}
  </div>`.replace("photos-shot", "gallery")));

await compose("media", 1280, 800, page(1280, 800, glow("rgba(255,110,40,.22)", "rgba(120,60,255,.14)"),
  `<div class="row" style="margin-top:56px">${phoneEl("library")}${phoneEl("title")}${phoneEl("series")}</div>`));
await compose("photos", 1280, 800, page(1280, 800, glow("rgba(255,150,120,.2)", "rgba(60,140,255,.16)"),
  `<div class="row" style="margin-top:56px">${phoneEl("files")}${phoneEl("gallery")}</div>`));
await compose("home", 1280, 800, page(1280, 800, glow("rgba(255,180,90,.2)", "rgba(90,120,255,.16)"),
  `<div class="row" style="margin-top:56px">${phoneEl("home")}${phoneEl("light")}${phoneEl("nas")}</div>`));
for (const n of ["desktop-library"]) {
  await compose(n, 1280, 820, page(1280, 820, glow("rgba(64,96,255,.26)", "rgba(255,120,40,.1)"),
    `<div class="browser" style="width:1120px;margin-top:50px"><div class="bar"><b style="background:#ff5f57"></b><b style="background:#febc2e"></b><b style="background:#28c840"></b>
      <span class="url">nas.your-tailnet.ts.net</span></div><img src="${src(n)}"></div>`));
}
process.exit(0);
