/* sw.js — keeps phoned's own files on the device, so that the installed app
 * opens at once, with or without the server. Only on https and localhost;
 * browsers don't allow it elsewhere. The server fills in the version and the
 * files. Nothing from /api ever passes through here. */
"use strict";
const VERSION = "__PAGE__", FILES = ["__FILES__"];
const CACHE = "phoned-" + VERSION, HOME = new URL("./", location).href;

addEventListener("install", (e) => e.waitUntil((async () => {
  const page = await fetch(HOME, { cache: "no-store" });
  // The server may have been updated since it gave out this file.
  if (!page.ok || !(await page.clone().text()).includes(`"${VERSION}"`)) throw new Error("not the page of this version");
  const cache = await caches.open(CACHE);
  await cache.addAll(FILES);
  await cache.put(HOME, page);
  await skipWaiting();
})()));

addEventListener("activate", (e) => e.waitUntil((async () => {
  for (const name of await caches.keys()) if (name.startsWith("phoned-") && name !== CACHE) await caches.delete(name);
  await clients.claim();
})()));

addEventListener("fetch", (e) => {
  const url = new URL(e.request.url), home = e.request.mode === "navigate" && url.origin + url.pathname === HOME;
  if (e.request.method !== "GET" || url.origin !== location.origin) return;
  if (home || url.searchParams.has("v") && !url.pathname.startsWith("/api/")) e.respondWith(answer(home ? HOME : e.request));
});

async function answer(what) {
  const cache = await caches.open(CACHE), known = await cache.match(what, { ignoreVary: true });
  if (known) return known;
  const fresh = await fetch(what);
  // Only what is exactly the file that was asked for.
  if (fresh.ok && /immutable/.test(fresh.headers.get("Cache-Control"))) await cache.put(what, fresh.clone());
  return fresh;
}
