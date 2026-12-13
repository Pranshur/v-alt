// How a share link is doing, in words and badges. The Shared tab and the Share sheet say the same.

export function endsText(l) {
  if (l.expired) return `ended ${new Date(l.expires * 1000).toLocaleDateString(undefined, { day: "numeric", month: "short" })}`;
  const h = (l.expires * 1000 - Date.now()) / 3600000;
  return h < 1 ? "ends within the hour" : h < 48 ? `ends in ${Math.round(h)} hours` : `ends in ${Math.round(h / 24)} days`;
}

export const opensText = (l) =>
  l.maxOpens ? `opened ${l.opens} of ${l.maxOpens}` : `opened ${l.opens} ${l.opens === 1 ? "time" : "times"}`;

// Badges, most important first: ended or used up (it no longer opens), ending within a day, and opened at all.
export function linkBadges(l) {
  const out = [];
  if (l.expired) out.push(["Expired", "bad"]);
  else if (l.usedUp) out.push(["Used up", "bad"]);
  else if (l.expires * 1000 - Date.now() < 86400000) out.push(["Ends soon", "warn"]);
  if (l.opens) out.push([`Opened ${l.opens}×`, "good"]);
  return out;
}

export const linkLive = (l) => !l.expired && !l.usedUp;
