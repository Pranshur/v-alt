// Subtitles as V-alt shows them: fetched once a visit and read into lines, each with when it starts and ends.
const loaded = new Map();
const TIME = /(?:(\d+):)?(\d{1,2}):(\d{2})[.,](\d{1,3})/;
const seconds = (m) => (+(m[1] || 0)) * 3600 + +m[2] * 60 + +m[3] + +m[4].padEnd(3, "0") / 1000;

// parseCues reads WebVTT or SubRip into [start, end, text], in order of start; styling marks are left out.
function parseCues(text) {
  const out = [];
  for (const block of text.replace(/\r/g, "").split(/\n{2,}/)) {
    const lines = block.split("\n");
    const at = lines.findIndex((l) => l.includes("-->"));
    if (at < 0) continue;
    const [a, b] = lines[at].split("-->");
    const s = TIME.exec(a), e = TIME.exec(b);
    if (!s || !e) continue;
    const words = lines.slice(at + 1).join("\n").replace(/<[^>]*>/g, "").replace(/\{\\[^}]*\}/g, "").trim();
    if (words) out.push([seconds(s), seconds(e), words]);
  }
  return out.sort((x, y) => x[0] - y[0]);
}

export function loadCues(url) {
  if (!loaded.has(url)) {
    loaded.set(url, fetch(url).then((r) => {
      if (!r.ok) throw new Error("subtitles unavailable");
      return r.text();
    }).then(parseCues).catch((err) => { loaded.delete(url); throw err; }));
  }
  return loaded.get(url);
}
