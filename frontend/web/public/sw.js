// Keeps the app's own code on the phone so it opens instantly. File names, photos and files are never stored here.
const CACHE = "vault-shell-57";

self.addEventListener("install", () => self.skipWaiting());
self.addEventListener("activate", (e) => {
  e.waitUntil((async () => {
    for (const k of await caches.keys()) if (k !== CACHE) await caches.delete(k);
    await self.clients.claim();
  })());
});

self.addEventListener("fetch", (e) => {
  const url = new URL(e.request.url);
  if (e.request.method !== "GET" || url.origin !== location.origin || url.pathname.startsWith("/api/")) return;
  const key = e.request.mode === "navigate" ? "/" : e.request;
  // The page itself: always the newest version when the NAS answers, the saved one only when it doesn't.
  if (e.request.mode === "navigate") {
    e.respondWith((async () => {
      const cache = await caches.open(CACHE);
      try {
        const res = await fetch(e.request);
        if (res.ok) cache.put("/", res.clone());
        return res;
      } catch {
        return (await cache.match("/")) || Response.error();
      }
    })());
    return;
  }
  e.respondWith((async () => {
    const cache = await caches.open(CACHE);
    const hit = await cache.match(key);
    const fresh = fetch(e.request).then((res) => {
      if (res.ok) cache.put(key, res.clone());
      return res;
    });
    if (hit) { e.waitUntil(fresh.catch(() => {})); return hit; }
    return fresh;
  })());
});

self.addEventListener("push", (e) => {
  let m = {};
  try { m = e.data.json(); } catch { /* an empty message still shows the title below */ }
  e.waitUntil(self.registration.showNotification(m.title || "Vault", { body: m.body || "", tag: m.tag || "vault", icon: "/icon-192.png", badge: "/icon-192.png", data: { link: m.link || "#/nas" } }));
});

self.addEventListener("notificationclick", (e) => {
  e.notification.close();
  // Only links inside Vault: a tap opens the page the message is about.
  const link = /^#\/[a-z]+$/.test(e.notification.data?.link || "") ? e.notification.data.link : "#/nas";
  e.waitUntil((async () => {
    const open = await self.clients.matchAll({ type: "window", includeUncontrolled: true });
    for (const c of open) { c.navigate("/" + link); return c.focus(); }
    return self.clients.openWindow("/" + link);
  })());
});
