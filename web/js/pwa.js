/* pwa.js — phoned as an installed app: getting it onto the home screen,
 * following the server's updates, and telling when a newer phoned is out. */
"use strict";

/* The version of this page. The server says which one it has; the demo has none. */
const PAGE = /^[0-9a-f]+$/.exec(document.querySelector('meta[name="version"]')?.content || "")?.[0] || "";

const App = {
  installed: !!navigator.standalone || matchMedia("(display-mode: standalone)").matches,
  ios: /iP(hone|ad|od)/.test(navigator.userAgent) || (navigator.platform === "MacIntel" && navigator.maxTouchPoints > 1),
  offer: null, // the browser's own way to install, if it has one
  next: "", ready: false, // the page the server has now, and whether it's here
  away: false, // the server has been out of reach for a while

  start() {
    if (PAGE && isSecureContext) navigator.serviceWorker?.register("sw.js").catch(() => {});
    addEventListener("beforeinstallprompt", (e) => { e.preventDefault(); this.offer = e; Home.notices(); emit("install"); });
    addEventListener("appinstalled", () => { this.offer = null; saved.set("noinstall", 1); Home.notices(); emit("install"); });
    let timer = 0, was = null;
    const reach = () => {
      if (S.live === was) return;
      was = S.live;
      clearTimeout(timer);
      if (S.live) { this.look(); this.hidden = false; if (this.away) { this.away = false; Home.notices(); } }
      else {
        document.documentElement.classList.add("offline");
        timer = setTimeout(() => { this.away = !!token; Home.notices(); Home.card(); }, 10000);
      }
    };
    on("live", reach);
    reach();
    setInterval(() => this.look(), 3600000);
    document.addEventListener("visibilitychange", () => this.look());
  },

  /* ---------- the page follows the server ---------- */

  /* phoned was updated, and this page belongs to the old one. */
  async renew(page) {
    if (this.next === page) return;
    this.next = page;
    const [tried, times] = (sessionStorage.getItem("phoned_renew") || "").split(" ");
    this.times = tried === page ? +times : 0;
    if (this.times > 1) return; // it keeps coming back old, so live with it
    try {
      const reg = isSecureContext && await navigator.serviceWorker?.getRegistration();
      if (reg && this.times) { // the stored files are in the way
        await reg.unregister();
        for (const name of await caches.keys()) await caches.delete(name);
      } else if (reg) {
        await reg.update();
        await this.settled(reg.installing || reg.waiting);
      }
    } catch { // the network is gone again
      this.next = "";
      return void setTimeout(() => S.live && this.renew(page), 8000);
    }
    this.ready = true;
    this.go();
    setInterval(() => this.go(), 2000);
    Home.notices();
  },
  settled: (worker) => new Promise((ok, no) => {
    const look = () => { if (!worker || worker.state === "activated") ok(); else if (worker.state === "redundant") no(); };
    worker?.addEventListener("statechange", look);
    setTimeout(no, 60000);
    look();
  }),
  /* What would be lost by loading the page anew. */
  busy() {
    const a = document.activeElement;
    return layers.length > 0 || Home.editing || Shell.wins.some((w) => w.el.querySelector("iframe"))
      || !!a?.matches("input,textarea") && !!a.value && !a.closest(".term");
  },
  go(anyway) {
    if (!this.ready || !(anyway || saved.get("updating") || !this.busy())) return;
    this.ready = false;
    sessionStorage.setItem("phoned_renew", `${this.next} ${this.times + 1}`);
    location.reload();
  },

  /* ---------- a newer phoned ---------- */

  /* Looks at most every six hours, and at once after an update. */
  async look() {
    if (!PAGE || !S.live || document.hidden) return;
    const [version, at] = (saved.get("looked") || "").split(" ");
    if (version === S.host.version && Date.now() - at < 6 * 3600000) return;
    saved.set("looked", `${S.host.version} ${Date.now()}`);
    try {
      const r = await api("POST", "/api/update/check", { again: false });
      saved.set("newer", r.newer ? r.latest : null);
      Home.notices();
    } catch { /* another time */ }
  },
  async update() {
    const r = await attempt(() => api("POST", "/api/update/check", { again: false }));
    if (!r) return;
    if (r.newer && !r.busy) {
      saved.set("updating", r.latest);
      if (!(await attempt(() => api("POST", "/api/update")))) return saved.set("updating", null);
    }
    saved.set("newer", null);
    const old = Shell.wins.find((w) => w.key === "settings");
    if (old) Shell.close(old); // a new one knows what's going on
    Shell.open("settings").el.querySelector(".software")?.scrollIntoView({ block: "center" });
  },

  /* ---------- onto the home screen ---------- */

  async install() {
    if (this.offer) {
      const offer = this.offer;
      this.offer = null; // it works only once
      offer.prompt();
      if ((await offer.userChoice).outcome === "dismissed") saved.set("noinstall", 1);
      Home.notices();
      return emit("install");
    }
    const steps = this.ios ? [
      [h("b", "Copy your sign-in link."), " The new app asks for it once.", h("button", { onclick: () => copyText(signInLink()) }, icon("copy"), "Copy link")],
      ["Tap ", h("b", "Share"), " in the browser, then ", h("b", "Add to Home Screen"), "."],
      ["Open phoned from there and paste the link."],
    ] : isSecureContext ? [["Open the browser's menu."], ["Choose ", h("b", "Install app"), " or ", h("b", "Add to Home screen"), "."]]
      : [["Browsers install apps only from a secure address. The app ", h("b", "Online"), " from the Store gives you one."], ["Open that address on this device, and choose ", h("b", "Install"), " in Settings again."]];
    sheet({ title: "Install phoned", sub: "It gets its own icon, uses the whole screen, and stays up to date by itself.",
      body: h("ol.steps", steps.map((s) => h("li", h("div", s)))) });
  },

  /* What the home screen should say about all this. */
  notes() {
    const list = [], newer = saved.get("newer");
    if (this.away && !this.hidden) list.push({ id: "away", kind: "warn", text: "Can't reach your server",
      more: location.hostname.endsWith(".ts.net") ? "Is Tailscale on, here and on the server?" : "Is it on? Is this device in its network?",
      yes: "Try again", go: () => { Live.tries = 0; Live.drop(); }, hide: () => { this.hidden = true; } });
    if (this.ready) list.push({ id: "renew", kind: "news", text: "phoned was updated", more: "Refreshing closes your open apps", yes: "Refresh", go: () => this.go(true) });
    else if (newer && newer !== S.host.version && newer !== saved.get("skip")) list.push({ id: "newer", kind: "news", text: `phoned ${newer} is here`, more: "Your apps keep running",
      yes: "Update", go: () => this.update(), hide: () => saved.set("skip", newer) });
    else if (PAGE && S.live && COARSE && !this.installed && (this.offer || this.ios) && !saved.get("noinstall")) list.push({ id: "install", kind: "news", text: "Install phoned as an app", more: "Opens faster, on the whole screen",
      yes: "Show me", go: () => this.install(), hide: () => saved.set("noinstall", 1) });
    return list;
  },
};
const signInLink = () => location.origin + location.pathname + "#t=" + token;

/* Android shows this color behind the status bar of an installed app. */
const TINTS = { dusk: "#35285a", tide: "#1c5266", ember: "#48213a", moss: "#25462f", slate: "#2a3245" };
function tint() {
  const color = Shell.active ? "#0b0e16" : TINTS[document.documentElement.dataset.wallpaper] || TINTS.dusk;
  const meta = document.querySelector('meta[name="theme-color"]');
  if (meta.content === color && document.documentElement.style.getPropertyValue("--edge")) return;
  meta.content = color;
  document.documentElement.style.setProperty("--edge", color);
  if (!navigator.standalone) return;
  // iPhones colour the strip behind the clock like what's fixed at the top, but only
  // look again when something appears or goes away there.
  document.getElementById("edge")?.remove();
  const strip = h("div", { id: "edge", "aria-hidden": "true" });
  document.body.append(strip);
  setTimeout(() => strip.remove(), 400);
}
