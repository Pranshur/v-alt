// Screens for the README: V-alt filled with a home's worth of things (films, photos, documents, lights), photographed
// as a phone and a TV and composed into docs/images. The films are Blender's open movies and the photos are CC0, so
// every picture can be shown; their credits are written to docs/images/CREDITS.md. Everything else is made up here.
// Usage: node e2e/showcase.mjs  (from frontend/web, after `npx vite build`; needs Chrome, Go and the internet the
// first time, for the pictures). OUT sets where the images go.
import { spawn, execFileSync } from "node:child_process";
import { createServer } from "node:http";
import { mkdtempSync, mkdirSync, writeFileSync, readFileSync, existsSync, utimesSync } from "node:fs";
import { createHash } from "node:crypto";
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

/* ---------- Films and series: Blender's open movies (CC BY), with their real posters ---------- */

// [title, year, minutes, genres, overview, poster, backdrop]: the pictures are files on Wikimedia Commons.
const FILMS = [
  ["Tears of Steel", 2012, 12, ["Science Fiction", "Action"], "In a future Amsterdam, a group of scientists stage a desperate plan to save the world from robots.", "Tos-poster.png", "Blendertof3.jpg"],
  ["Sintel", 2010, 15, ["Fantasy", "Adventure"], "A lone girl crosses a harsh world to find the baby dragon she once rescued.", "Sintel_poster.jpg", "Sintel_poster.jpg"],
  ["Charge", 2022, 4, ["Science Fiction", "Action"], "In an energy-starved future, an old man breaks into an oil facility, and meets the robot that guards it.", "Charge_-_Blender_Open_Movie-YouTube_thumbnail.jpg", "Charge_-_Blender_Open_Movie-YouTube_thumbnail.jpg"],
  ["Spring", 2019, 8, ["Fantasy", "Animation"], "A shepherd girl and her dog face ancient spirits to keep the cycle of life going.", "Spring2019PillarPosterBlender.jpg", "Spring2019PillarPosterBlender.jpg"],
  ["Cosmos Laundromat", 2015, 12, ["Comedy", "Science Fiction"], "On a desolate island, a sheep tired of life meets a salesman who offers him the gift of a lifetime.", "CosmosLaundromatPoster.jpg", "CosmosLaundromatPoster.jpg"],
  ["Big Buck Bunny", 2008, 10, ["Comedy", "Animation"], "A gentle giant of a rabbit gets his own back on three bullies of the forest.", "Big_buck_bunny_poster_big.jpg", "Big_Buck_Bunny_-_forest.jpg"],
  ["Elephants Dream", 2006, 11, ["Science Fiction", "Animation"], "Two men explore an endless machine, and each sees something different in it.", "ElephantsDreamPoster.jpg", "ElephantsDreamPoster.jpg"],
  ["Coffee Run", 2020, 3, ["Drama", "Animation"], "A young woman's life rushes past her, one cup of coffee at a time.", "Coffee_Run-movie_poster.png", "Coffee_Run-movie_poster.png"],
  ["Glass Half", 2015, 3, ["Comedy", "Animation"], "Two art critics can't agree on anything in the gallery.", "Glass_Half_-_screenshot-intro_scene.png", "Glass_Half_-_screenshot-intro_scene.png"],
];
// [title, year, overview, poster, backdrop, [episode, still]...]
const SERIES = [
  ["Caminandes", 2013, "Koro the llama will go to any length to reach the grass on the other side of the fence.", "Pablo_Vazquez_-_Caminandes_-_Episode_1_-_Llama_Drama_-_Cover_thumbnail.png", "Caminandes_gran_dillama.png",
    [["Llama Drama", "Pablo_Vazquez_-_Caminandes_-_Episode_1_-_Llama_Drama_-_Cover_thumbnail.png"], ["Gran Dillama", "Caminandes_gran_dillama.png"], ["Llamigos", "Caminandes_gran_dillama.png"]]],
];
const slug = (t) => t.toLowerCase().replace(/[^a-z0-9]+/g, "-");
const ALL = [...SERIES.map((s, i) => ({ kind: "tv", id: 8000 + i, title: s[0], year: s[1], overview: s[2], poster: s[3], backdrop: s[4], eps: s[5], genres: ["Comedy", "Animation"] })),
  ...FILMS.map((f, i) => ({ kind: "movie", id: 7000 + i, title: f[0], year: f[1], minutes: f[2], genres: f[3], overview: f[4], poster: f[5], backdrop: f[6] }))];

/* ---------- Photos: CC0 photographs, in albums ---------- */

// [album, day, picture, photographer, where it's from]
const PHOTOS = [
  ["Iceland","2026-10-11","https://cdn.stocksnap.io/img-thumbs/960w/AF9QPX5P5T.jpg","Joe deSousa","https://stocksnap.io/photo/waterfall-iceland-AF9QPX5P5T"],
  ["Iceland","2026-10-12","https://cdn.stocksnap.io/img-thumbs/960w/C2T1SICGPF.jpg","Stefan Stefancik","https://stocksnap.io/photo/nature-aurora-C2T1SICGPF"],
  ["Iceland","2026-10-13","https://cdn.stocksnap.io/img-thumbs/960w/UPH5IH4QQO.jpg","Sean O' Riordan","https://stocksnap.io/photo/winter-aurora-UPH5IH4QQO"],
  ["Iceland","2026-10-14","https://cdn.stocksnap.io/img-thumbs/960w/EWT2VGAAS0.jpg","Vincent Guth","https://stocksnap.io/photo/aurora-green-EWT2VGAAS0"],
  ["Iceland","2026-10-15","https://cdn.stocksnap.io/img-thumbs/960w/LO1V6XOYVA.jpg","Forrest Cavale","https://stocksnap.io/photo/aurora-green-LO1V6XOYVA"],
  ["Iceland","2026-10-16","https://cdn.stocksnap.io/img-thumbs/960w/MBYQ4WWXQJ.jpg","Vincent Guth","https://stocksnap.io/photo/aurora-green-MBYQ4WWXQJ"],
  ["Iceland","2026-10-17","https://cdn.stocksnap.io/img-thumbs/960w/JNMTVSOWB1.jpg","Tim Gouw","https://stocksnap.io/photo/waterfall-cliff-JNMTVSOWB1"],
  ["Iceland","2026-10-18","https://cdn.stocksnap.io/img-thumbs/960w/6DND7ZF9R2.jpg","Nathan Anderson","https://stocksnap.io/photo/aurora-green-6DND7ZF9R2"],
  ["Swiss Alps","2026-08-01","https://cdn.stocksnap.io/img-thumbs/960w/WL4Q1JLUDJ.jpg","Bonnie Moreland","https://stocksnap.io/photo/mountains-lake-WL4Q1JLUDJ"],
  ["Swiss Alps","2026-08-02","https://cdn.stocksnap.io/img-thumbs/960w/KDQNVQNBYD.jpg","Bonnie Moreland","https://stocksnap.io/photo/mountains-lake-KDQNVQNBYD"],
  ["Swiss Alps","2026-08-03","https://cdn.stocksnap.io/img-thumbs/960w/KN8PAB7LO6.jpg","Travel Adventures","https://stocksnap.io/photo/snowy-mountains-KN8PAB7LO6"],
  ["Swiss Alps","2026-08-04","https://cdn.stocksnap.io/img-thumbs/960w/ZG0Z82WYGE.jpg","Bonnie Moreland","https://stocksnap.io/photo/snowy-mountains-ZG0Z82WYGE"],
  ["Swiss Alps","2026-08-05","https://cdn.stocksnap.io/img-thumbs/960w/H2ALENWLHR.jpg","Sergei Gussev","https://stocksnap.io/photo/snowy-mountains-H2ALENWLHR"],
  ["Swiss Alps","2026-08-06","https://cdn.stocksnap.io/img-thumbs/960w/6XLV1LZKED.jpg","Johannes Plenio","https://stocksnap.io/photo/sunlight-clouds-6XLV1LZKED"],
  ["Swiss Alps","2026-08-07","https://cdn.stocksnap.io/img-thumbs/960w/GHDIEIU3J5.jpg","Bonnie Moreland","https://stocksnap.io/photo/sunset-water-GHDIEIU3J5"],
  ["Swiss Alps","2026-08-08","https://cdn.stocksnap.io/img-thumbs/960w/JLQ6RNA4IB.jpg","Ian Livesey","https://stocksnap.io/photo/sunset-dawn-JLQ6RNA4IB"],
  ["Goa","2026-06-21","https://cdn.stocksnap.io/img-thumbs/960w/AMXMQQWNQJ.jpg","Ken Cooper","https://stocksnap.io/photo/beach-sunset-AMXMQQWNQJ"],
  ["Goa","2026-06-22","https://cdn.stocksnap.io/img-thumbs/960w/Y98XKZNQ63.jpg","Fré Sonneveld","https://stocksnap.io/photo/beach-sunset-Y98XKZNQ63"],
  ["Goa","2026-06-23","https://cdn.stocksnap.io/img-thumbs/960w/E51N1IF81B.jpg","Kristin Hardwick","https://stocksnap.io/photo/beach-sunset-E51N1IF81B"],
  ["Goa","2026-06-24","https://cdn.stocksnap.io/img-thumbs/960w/DULFWH1DHX.jpg","Elliott Chau","https://stocksnap.io/photo/beach-sunset-DULFWH1DHX"],
  ["Goa","2026-06-25","https://cdn.stocksnap.io/img-thumbs/960w/0YJMZ7S8NH.jpg","Kristin Hardwick","https://stocksnap.io/photo/beach-sunset-0YJMZ7S8NH"],
  ["Goa","2026-06-26","https://cdn.stocksnap.io/img-thumbs/960w/SOVI5WPLAM.jpg","Wyncliffe","https://stocksnap.io/photo/beach-sunset-SOVI5WPLAM"],
  ["Goa","2026-06-27","https://cdn.stocksnap.io/img-thumbs/960w/LYPEC6VXUQ.jpg","Dana Tentis","https://stocksnap.io/photo/beach-sunset-LYPEC6VXUQ"],
  ["Vermont","2025-10-11","https://cdn.stocksnap.io/img-thumbs/960w/2CH3OLNYOZ.jpg","Mary","https://stocksnap.io/photo/autumn-forest-2CH3OLNYOZ"],
  ["Vermont","2025-10-12","https://cdn.stocksnap.io/img-thumbs/960w/L3G8OQESTP.jpg","Matt Moloney","https://stocksnap.io/photo/autumn-forest-L3G8OQESTP"],
  ["Vermont","2025-10-13","https://cdn.stocksnap.io/img-thumbs/960w/KCZNDRYSHE.jpg","JJ Skys the Limit","https://stocksnap.io/photo/autumn-forest-KCZNDRYSHE"],
  ["Vermont","2025-10-14","https://cdn.stocksnap.io/img-thumbs/960w/SD7NLE1ISK.jpg","Tricia Gray","https://stocksnap.io/photo/autumn-forest-SD7NLE1ISK"],
  ["Vermont","2025-10-15","https://cdn.stocksnap.io/img-thumbs/960w/T23T6PWH3D.jpg","Elliott Chau","https://stocksnap.io/photo/morning-sunrise-T23T6PWH3D"],
  ["Vermont","2025-10-16","https://cdn.stocksnap.io/img-thumbs/960w/N8FFPZPRV4.jpg","Matt Moloney","https://stocksnap.io/photo/autumn-forest-N8FFPZPRV4"],
  ["Vermont","2025-10-17","https://cdn.stocksnap.io/img-thumbs/960w/FFPKH3BW7P.jpg","Tricia Gray","https://stocksnap.io/photo/autumn-forest-FFPKH3BW7P"],
  ["Rajasthan","2025-12-21","https://cdn.stocksnap.io/img-thumbs/960w/16UVXU0SUJ.jpg","Rubén Bagüés","https://stocksnap.io/photo/nature-landscape-16UVXU0SUJ"],
  ["Rajasthan","2025-12-22","https://cdn.stocksnap.io/img-thumbs/960w/LYIVN7RMQP.jpg","Lionello DelPiccolo","https://stocksnap.io/photo/nature-landscape-LYIVN7RMQP"],
  ["Rajasthan","2025-12-23","https://cdn.stocksnap.io/img-thumbs/960w/6B157QDA6Q.jpg","Oday Hazeem","https://stocksnap.io/photo/nature-landscape-6B157QDA6Q"],
  ["Rajasthan","2025-12-24","https://cdn.stocksnap.io/img-thumbs/960w/7C5AC54FE3.jpg","Fabio Rose","https://stocksnap.io/photo/sand-dunes-7C5AC54FE3"],
  ["Rajasthan","2025-12-25","https://cdn.stocksnap.io/img-thumbs/960w/JK4GWJSWQD.jpg","Tyler Lastovich","https://stocksnap.io/photo/rocky-hills-JK4GWJSWQD"],
  ["Rajasthan","2025-12-26","https://cdn.stocksnap.io/img-thumbs/960w/TKAW6HFXRV.jpg","The Lazy Artist Gallery","https://stocksnap.io/photo/couple-love-TKAW6HFXRV"],
  ["City nights","2026-03-01","https://cdn.stocksnap.io/img-thumbs/960w/KDOIQSH4ZW.jpg","Verne Ho","https://stocksnap.io/photo/cityscape-skyline-KDOIQSH4ZW"],
  ["City nights","2026-03-02","https://cdn.stocksnap.io/img-thumbs/960w/H01L2BILXC.jpg","Joey Kyber","https://stocksnap.io/photo/night-dark-H01L2BILXC"],
  ["City nights","2026-03-03","https://cdn.stocksnap.io/img-thumbs/960w/P5M4OGVMEP.jpg","Ben Cheung","https://stocksnap.io/photo/architecture-buildings-P5M4OGVMEP"],
  ["City nights","2026-03-04","https://cdn.stocksnap.io/img-thumbs/960w/T3106QPAFW.jpg","Zukiman Mohamad","https://stocksnap.io/photo/city-landscape-T3106QPAFW"],
  ["City nights","2026-03-05","https://cdn.stocksnap.io/img-thumbs/960w/EFMLJD0R2I.jpg","Riku Lu","https://stocksnap.io/photo/buildings-skyline-EFMLJD0R2I"],
  ["City nights","2026-03-06","https://cdn.stocksnap.io/img-thumbs/960w/4JV6F6555N.jpg","Anders Jildén","https://stocksnap.io/photo/newyork-city-4JV6F6555N"],
  ["City nights","2026-03-07","https://cdn.stocksnap.io/img-thumbs/960w/ABQ2P11LPW.jpg","Sasha • Instagram.com/sanfrancisco","https://stocksnap.io/photo/architecture-buildings-ABQ2P11LPW"],
  ["Croatia","2026-05-11","https://cdn.stocksnap.io/img-thumbs/960w/XIQF1MOR22.jpg","Milada Vigerova","https://stocksnap.io/photo/waterfall-river-XIQF1MOR22"],
  ["Croatia","2026-05-12","https://cdn.stocksnap.io/img-thumbs/960w/M2JCZS62IJ.jpg","Bonnie Moreland","https://stocksnap.io/photo/waterfall-nature-M2JCZS62IJ"],
  ["Croatia","2026-05-13","https://cdn.stocksnap.io/img-thumbs/960w/3H4LSAL57D.jpg","Luis Poletti","https://stocksnap.io/photo/iguazufalls-waterfalls-3H4LSAL57D"],
  ["Croatia","2026-05-14","https://cdn.stocksnap.io/img-thumbs/960w/UPM8OPKZCT.jpg","Wil Stewart","https://stocksnap.io/photo/cliff-waterfall-UPM8OPKZCT"],
  ["Croatia","2026-05-15","https://cdn.stocksnap.io/img-thumbs/960w/Q7STENMU1K.jpg","Elliott Chau","https://stocksnap.io/photo/waterfall-nature-Q7STENMU1K"],
  ["Everyday","2026-11-01","https://cdn.stocksnap.io/img-thumbs/960w/ME0VNF7K74.jpg","Leeroy","https://stocksnap.io/photo/coffee-cafe-ME0VNF7K74"],
  ["Everyday","2026-11-02","https://cdn.stocksnap.io/img-thumbs/960w/8LESCLX98V.jpg","Tadas Mikuckis","https://stocksnap.io/photo/coffee-cafe-8LESCLX98V"],
  ["Everyday","2026-11-03","https://cdn.stocksnap.io/img-thumbs/960w/8PJPE1TJ8X.jpg","Chevanon","https://stocksnap.io/photo/coffee-cafe-8PJPE1TJ8X"],
  ["Everyday","2026-11-04","https://cdn.stocksnap.io/img-thumbs/960w/452RWQUM4W.jpg","Ross Parmly","https://stocksnap.io/photo/coffee-cafe-452RWQUM4W"],
  ["Everyday","2026-11-05","https://cdn.stocksnap.io/img-thumbs/960w/30CA0EE09A.jpg","Jay Mantri","https://stocksnap.io/photo/coffee-cafe-30CA0EE09A"],
  ["Everyday","2026-11-06","https://cdn.stocksnap.io/img-thumbs/960w/VQ7MOYUFIE.jpg","Lesly Juarez","https://stocksnap.io/photo/coffee-cafe-VQ7MOYUFIE"],
];

/* ---------- The pictures, fetched once and kept ---------- */

const CACHE = join(tmpdir(), "valt-showcase-cache");
mkdirSync(CACHE, { recursive: true });
const UA = { "User-Agent": "valt-showcase/1.0 (open-source README screenshots)" };
const cached = async (key, url) => {
  const f = join(CACHE, createHash("sha1").update(key).digest("hex"));
  if (existsSync(f)) return readFileSync(f);
  for (let i = 0; i < 4; i++) {
    try { const r = await fetch(url, { headers: UA }); if (r.ok) { const b = Buffer.from(await r.arrayBuffer()); writeFileSync(f, b); return b; } } catch { /* again */ }
    await sleep(3000 * (i + 1));
  }
  throw new Error("couldn't fetch " + url);
};
// The Commons files at 1280 px wide, with who made them and their licence.
const commonsFiles = [...new Set(ALL.flatMap((x) => [x.poster, x.backdrop, ...(x.eps || []).map((e) => e[1])]))];
const infoFile = join(CACHE, "commons-info.json");
let info = existsSync(infoFile) ? JSON.parse(readFileSync(infoFile, "utf8")) : {};
if (commonsFiles.some((f) => !info[f])) {
  const r = await fetch("https://commons.wikimedia.org/w/api.php", { method: "POST", headers: { ...UA, "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({ action: "query", format: "json", prop: "imageinfo", iiprop: "url|extmetadata", iiurlwidth: "1280", titles: commonsFiles.map((f) => "File:" + f).join("|") }) });
  const d = await r.json();
  const norm = Object.fromEntries((d.query.normalized || []).map((n) => [n.to, n.from.slice(5)]));
  for (const p of Object.values(d.query.pages)) {
    const ii = p.imageinfo[0], m = ii.extmetadata;
    info[norm[p.title] || p.title.slice(5)] = { url: ii.thumburl, page: ii.descriptionurl, licence: m.LicenseShortName?.value, artist: (m.Artist?.value || "").replace(/<[^>]+>/g, "").replace(/\s+/g, " ").trim() };
  }
  writeFileSync(infoFile, JSON.stringify(info));
}
const pictures = {};
for (const f of commonsFiles) { pictures[f] = await cached(f, info[f].url); }
const photoBytes = [];
for (const [, , url] of PHOTOS) photoBytes.push(await cached(url, url));
console.log("pictures ready");
writeFileSync(join(OUT, "CREDITS.md"), `# Credits for the pictures

The screens in the README show these works. Nothing else in them is real.

## Films

Blender Foundation open movies, from Wikimedia Commons:

${ALL.map((x) => `- **${x.title}** (${x.year}): ${[...new Set([x.poster, x.backdrop, ...(x.eps || []).map((e) => e[1])])].map((f) => `[${f.replace(/_/g, " ")}](${info[f].page}), ${info[f].artist || "Blender Foundation"}, ${info[f].licence}`).join("; ")}`).join("\n")}

## Photos

All CC0 (public domain dedication):

${PHOTOS.map(([album, , , who, from]) => `- ${album}: [${who}](${from})`).join("\n")}
`);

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
for (const x of ALL.filter((a) => a.kind === "movie")) {
  mkdirSync(join(root, `.nas_movies/${x.title} (${x.year})`), { recursive: true });
  writeFileSync(join(root, `.nas_movies/${x.title} (${x.year})/${x.title.replace(/ /g, ".")}.${x.year}.1080p.WEB-DL.mkv`), "film");
}
for (const x of ALL.filter((a) => a.kind === "tv")) {
  mkdirSync(join(root, `.nas_tvshows/${x.title}/Season 1`), { recursive: true });
  x.eps.forEach((_, e) => writeFileSync(join(root, `.nas_tvshows/${x.title}/Season 1/${x.title}.S01E0${e + 1}.1080p.mkv`), "ep"));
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
await cdp("Page.enable"); await cdp("Runtime.enable");

// The film database, answered here with the titles above.
// What's shown first on the TV and in Discover.
const TRENDING = ["Tears of Steel", "Caminandes", "Spring", "Sintel", "Cosmos Laundromat", "Charge", "Big Buck Bunny", "Elephants Dream", "Coffee Run", "Glass Half"];
const ext = (f) => (/\.png$/i.test(f) ? "png" : "jpg");
const served = {}; // the picture names the film database hands out, and their files
const pic = (x, what, file) => { const n = `${slug(x.title)}-${what}.${ext(file)}`; served[n] = file; return "/" + n; };
function filmDatabase(p) {
  const u = new URL(p.request.url);
  let type = "application/json", body;
  const find = (q) => ALL.find((x) => slug(x.title) === slug(q || ""));
  const tmdb = (x) => ({ id: x.id, media_type: x.kind, [x.kind === "movie" ? "title" : "name"]: x.title, [x.kind === "movie" ? "release_date" : "first_air_date"]: `${x.year}-04-10`,
    overview: x.overview, poster_path: pic(x, "p", x.poster), backdrop_path: pic(x, "b", x.backdrop), genre_ids: [16], original_language: "en" });
  if (u.pathname.endsWith("/api/suggest-key")) body = q({ key: "showcase" });
  else if (u.host === "api.themoviedb.org" && u.pathname.includes("/search/")) {
    const hit = find(u.searchParams.get("query"));
    body = q({ results: hit ? [tmdb(hit)] : [] });
  } else if (u.host === "api.themoviedb.org" && /trending|popular|top_rated|recommendations|similar|discover/.test(u.pathname)) {
    body = q({ results: TRENDING.map(find).map(tmdb) });
  } else if (u.host === "api.themoviedb.org" && /\/tv\/(\d+)\/season\/(\d+)$/.test(u.pathname)) {
    const x = ALL.find((a) => a.id === +u.pathname.split("/")[4]);
    body = q({ episodes: (x?.eps || []).map(([name, still], k) => ({ episode_number: k + 1, season_number: 1, name, air_date: `${x.year + k}-04-10`, runtime: 3, overview: "", still_path: pic(x, "e" + k, still) })) });
  } else if (u.host === "api.themoviedb.org" && /\/(movie|tv)\/(\d+)$/.test(u.pathname)) {
    const x = ALL.find((a) => a.id === +u.pathname.split("/").pop());
    body = q({ ...(x ? tmdb(x) : {}), runtime: x?.minutes, genres: (x?.genres || []).map((name, k) => ({ id: k + 1, name })), tagline: "",
      seasons: x?.kind === "tv" ? [{ season_number: 1, name: "Season 1", episode_count: x.eps.length }] : undefined,
      credits: { cast: [] }, videos: { results: [] }, images: { logos: [] } });
  } else if (u.host === "api.themoviedb.org") body = q({ results: [], episodes: [], cast: [] });
  else {
    const n = u.pathname.split("/").pop();
    type = n.endsWith(".png") ? "image/png" : "image/jpeg";
    body = pictures[served[n]] || Buffer.alloc(0);
  }
  ws.send(JSON.stringify({ id: ++id, method: "Fetch.fulfillRequest", params: { requestId: p.requestId, responseCode: 200,
    responseHeaders: [{ name: "Content-Type", value: type }, { name: "Access-Control-Allow-Origin", value: "*" }], body: Buffer.from(body).toString("base64") } }));
}

/* ---------- Photos, in their albums, dated by the day they were taken ---------- */

PHOTOS.forEach(([album, day], k) => {
  const dir = join(root, "Photos", album);
  mkdirSync(dir, { recursive: true });
  const at = new Date(`${day}T${String(8 + (k % 10)).padStart(2, "0")}:${String((k * 7) % 60).padStart(2, "0")}:00`);
  const file = join(dir, `IMG_${day.replace(/-/g, "")}_${String(100000 + k * 731).slice(-6)}.jpg`);
  writeFileSync(file, photoBytes[k]);
  utimesSync(file, at, at);
});
console.log("placed", PHOTOS.length, "photos");
// Without the Pi's JPEG tools (they need Linux's ionice), so previews come from Go's own decoder anywhere.
const server = spawn(bin, ["-dev", "-require-mount=false", "-root", root, "-state", state, "-addr", "127.0.0.1:" + PORT], { stdio: "ignore", env: { ...process.env, PATH: "/usr/bin:/bin" } });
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
await post("api/progress", { path: `.nas_movies/Sintel (2010)/Sintel.2010.1080p.WEB-DL.mkv`, position: 380, duration: 888 });
await post("api/progress", { path: `.nas_tvshows/Caminandes/Season 1/Caminandes.S01E02.1080p.mkv`, position: 60, duration: 146 });
await post("api/progress", { path: `.nas_movies/Spring (2019)/Spring.2019.1080p.WEB-DL.mkv`, position: 300, duration: 464 });
await cdp("Page.navigate", { url: BASE + "#/library/mine" });
await until(`document.querySelectorAll('.title-card img').length>=6`, "posters", 30000);
await sleep(3000); await shot("library");

await ev(`[...document.querySelectorAll('.title-card')].find(c=>/Tears of Steel/.test(c.textContent))?.click()`);
await sleep(3500); await shot("title");

await cdp("Page.navigate", { url: BASE + "#/library/mine" }); await sleep(1500);
await ev(`[...document.querySelectorAll('.title-card')].find(c=>/Caminandes/.test(c.textContent))?.click()`);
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

// The TV: the same page as the Android TV app shows it, driven with a remote's keys.
await cdp("Emulation.setDeviceMetricsOverride", { width: 1920, height: 1080, deviceScaleFactor: 1, mobile: false });
await cdp("Page.addScriptToEvaluateOnNewDocument", { source: `if (location.search.includes("tv")) window.VaultApp = { tv: () => true, version: () => 99, play: () => {} };` });
const key = async (k, code, n = 1) => { for (let i = 0; i < n; i++) { for (const type of ["keyDown", "keyUp"]) await cdp("Input.dispatchKeyEvent", { type, key: k, code: k, windowsVirtualKeyCode: code }); await sleep(350); } };
const K = { up: ["ArrowUp", 38], down: ["ArrowDown", 40], left: ["ArrowLeft", 37], right: ["ArrowRight", 39], ok: ["Enter", 13] };
const press = (k, n) => key(...K[k], n);
const menu = async (label) => { // up to the menu, along to the screen, and down into it
  await press("up", 4);
  const at = await ev(`[...document.querySelectorAll(".tv-pill")].findIndex((p)=>p.getAttribute("aria-label")===${q(label)})`);
  const now = await ev(`[...document.querySelectorAll(".tv-pill")].findIndex((p)=>p.classList.contains("on"))`);
  await press(at > now ? "right" : "left", Math.abs(at - now)); await sleep(1200); await press("down"); await sleep(1500);
};
await cdp("Page.navigate", { url: BASE + "?tv" });
await until(`!!document.querySelector(".tv-hero h1")?.textContent`, "the TV's home", 20000);
await sleep(5000); await shot("tv-home");
await press("down", 2); await sleep(2500); await shot("tv-rows");
await menu("Films & Series"); await sleep(2500); await shot("tv-films");
await menu("Photos"); await sleep(3000); await press("down"); await sleep(2000); await shot("tv-photos");
await menu("House"); await sleep(2500); await press("right", 2); await sleep(800); await shot("tv-house");
await menu("NAS"); await sleep(3000); await shot("tv-nas");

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
// A TV: the screen in a thin black frame, standing on a slim foot.
const tvEl = (n, w, extra = "") => `<div class="tv" style="width:${w}px;${extra}"><div class="tvs"><img src="${src(n)}"></div><b></b></div>`;
const style = `<style>
  .tv { position: relative; flex: none; }
  .tvs { padding: 7px; border-radius: 14px; background: #050506; box-shadow: 0 0 0 1px #2c2c30, 0 50px 120px rgba(0,0,0,.7); }
  .tvs img { display: block; width: 100%; border-radius: 6px; }
  .tv b { display: block; width: 26%; height: 8px; margin: 0 auto; border-radius: 0 0 8px 8px; background: linear-gradient(#2a2a2e, #111); }
  .duo { position: relative; display: flex; justify-content: center; align-items: flex-end; }
  .duo .phone { position: absolute; right: 46px; bottom: -14px; width: 236px; }
</style>`;
const duo = (tv, ph, w = 960) => `${style}<div class="duo" style="margin-top:46px;width:1280px">${tvEl(tv, w, "margin-right:230px")}${phoneEl(ph)}</div>`;

await compose("hero", 1280, 760, page(1280, 760, glow("rgba(90,120,255,.34)", "rgba(255,140,60,.14)"), `
  <div style="display:flex;align-items:center;gap:16px;margin-top:46px"><img src="file://${icon}" style="width:56px;height:56px;border-radius:13px">
    <span style="font-size:50px;font-weight:700;letter-spacing:-1.4px">V-alt</span></div>
  ${duo("tv-rows", "library")}`));
await compose("media", 1280, 650, page(1280, 650, glow("rgba(80,140,255,.24)", "rgba(255,110,40,.12)"), duo("tv-films", "title")));
await compose("photos", 1280, 650, page(1280, 650, glow("rgba(120,200,255,.2)", "rgba(80,255,170,.1)"), duo("tv-photos", "gallery")));
await compose("home", 1280, 650, page(1280, 650, glow("rgba(255,90,120,.22)", "rgba(90,120,255,.16)"), duo("tv-house", "nas")));
process.exit(0);
