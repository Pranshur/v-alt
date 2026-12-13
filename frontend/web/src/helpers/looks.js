// Looks for a light strip: colours along it, split into equal parts or blended into each other, still or moving;
// and how one is drawn on the page, as the strip would show it.

export const MOTIONS = [["still", "Still"], ["flow", "Flow"], ["breathe", "Breathe"], ["jump", "Jump"], ["strobe", "Strobe"]];

// Ready-made looks, each a mix of colours and a way of moving.
export const EFFECTS = [
  { name: "Rainbow", colours: ["#ff0000", "#ff8a00", "#ffe600", "#22e05a", "#00c8ff", "#2f5bff", "#b03dff"], blend: true, motion: "still" },
  { name: "Rainbow flow", colours: ["#ff0000", "#ff8a00", "#ffe600", "#22e05a", "#00c8ff", "#2f5bff", "#b03dff"], blend: true, motion: "flow", speed: 55 },
  { name: "Sunset", colours: ["#ff2a00", "#ff6a00", "#ffae42", "#ff3d6e"], blend: true, motion: "flow", speed: 20 },
  { name: "Ocean", colours: ["#0020ff", "#0090ff", "#00e0d0", "#0050ff"], blend: true, motion: "flow", speed: 25 },
  { name: "Aurora", colours: ["#00ff88", "#00b4ff", "#7a2cff", "#00ffcc"], blend: true, motion: "flow", speed: 15 },
  { name: "Fire", colours: ["#ff1a00", "#ff5a00", "#ff9a00", "#ff3000"], blend: true, motion: "flow", speed: 70 },
  { name: "Forest", colours: ["#0f8a2a", "#5ad400", "#00b36b"], blend: true, motion: "breathe", speed: 25 },
  { name: "Neon", colours: ["#ff00c8", "#00f0ff"], blend: true, motion: "flow", speed: 40 },
  { name: "Candle", colours: ["#ff8a1a"], motion: "breathe", speed: 30 },
  { name: "Party", colours: ["#ff0000", "#00ff3c", "#0040ff", "#ffe600"], motion: "jump", speed: 60 },
  { name: "Disco", colours: ["#ff00aa", "#00e5ff", "#ffe600", "#7a00ff"], motion: "strobe", speed: 55 },
  { name: "Siren", colours: ["#ff0000", "#0030ff"], motion: "strobe", speed: 80 },
];

// Whites, warm to cool, as a bulb's colour temperatures look (about 2200 K to 6500 K).
export const WHITES = [["#ff9f45", "Candlelight"], ["#ffc287", "Warm white"], ["#ffe2c2", "Soft white"], ["#ffffff", "White"], ["#dbe7ff", "Daylight"]];

export const PRESETS = ["#ffd9a0", "#ffffff", "#ff2a1f", "#ff8a00", "#ffd400", "#2bd45a", "#00d1ff", "#0a6dff", "#9b4dff", "#ff3fa4"];

// The look as a CSS background along the strip. A flowing blend comes round to its first colour again.
export function stripCSS(look) {
  if (!look) return "#333";
  if (look.effect) return "linear-gradient(90deg, #ff0000, #ffe600, #22e05a, #00c8ff, #2f5bff, #b03dff, #ff0000)";
  const c = look.colours || [];
  if (c.length === 1) return c[0];
  if (look.blend) {
    const ring = look.motion === "flow" ? [...c, c[0]] : c;
    return `linear-gradient(90deg, ${ring.join(", ")})`;
  }
  const stops = c.map((x, i) => `${x} ${(i * 100) / c.length}% ${((i + 1) * 100) / c.length}%`);
  return `linear-gradient(90deg, ${stops.join(", ")})`;
}

// How long one round of its movement takes on the page, from its speed (1 slow to 100 fast).
export const period = (speed = 50) => `${(0.6 + ((100 - speed) / 100) * 5.4).toFixed(2)}s`;

export const sameLook = (a, b) => !!a && !!b && (a.effect || 0) === (b.effect || 0) && !!a.blend === !!b.blend && (a.motion || "still") === (b.motion || "still") && (a.colours || []).join() === (b.colours || []).join();
