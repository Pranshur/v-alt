// When a scheduled job runs next, as people say it: "tonight at 3:00 am", "tomorrow at 4:00 am", "Sat 28 Nov at 3:00 am".
export function nextLabel(sec) {
  if (!sec) return "";
  const t = new Date(sec * 1000), now = new Date();
  const time = t.toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" });
  if (t <= now) return "within the hour";
  const day = (d) => new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime();
  const days = Math.round((day(t) - day(now)) / 86400000);
  if (days === 0) return `${t.getHours() >= 18 || t.getHours() < 5 ? "tonight" : "today"} at ${time}`;
  if (days === 1) return `${t.getHours() < 5 ? "tonight" : "tomorrow"} at ${time}`;
  return `${t.toLocaleDateString(undefined, { weekday: "short", day: "numeric", month: "short" })} at ${time}`;
}

// An hour of the day, as this device writes times ("3 am", "15:00").
export const timeLabel = (h, m = 0) => new Date(2000, 0, 1, h, m).toLocaleTimeString(undefined, { hour: "numeric", minute: "2-digit" });
export const OFTEN = [["daily", "Daily"], ["weekly", "Weekly"], ["monthly", "Monthly"]];
