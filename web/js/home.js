/* home.js — the home screen: icons, dock, the server card, notices, and
 * arranging icons by dragging. */
"use strict";

const SYSTEM = {
  terminal: { name: "Terminal", icon: "terminal", color: "#1c2436" },
  store: { name: "Store", icon: "store", color: "#2f73e0" },
  tasks: { name: "Tasks", icon: "tasks", color: "#1f9d76" },
  settings: { name: "Settings", icon: "settings", color: "#5a6b86" },
};

const WALLPAPERS = { dusk: "Dusk", tide: "Tide", ember: "Ember", moss: "Moss", slate: "Slate" };

/* keyed() updates a list in place: elements survive as long as their item
 * does, so focus, scrolling and animations aren't lost on every update. */
function keyed(box, items, key, make, update) {
  const old = box.known || new Map(), next = new Map();
  let at = box.firstChild;
  for (const it of items) {
    const k = key(it), el = old.get(k) || make(it);
    update?.(el, it);
    next.set(k, el);
    if (el === at) at = at.nextSibling; else box.insertBefore(el, at);
  }
  for (const [k, el] of old) if (!next.has(k)) el.remove();
  box.known = next;
}

/* ---------- opening apps ---------- */

function launch(a, from) {
  // An app that failed shows why instead of just failing again.
  const look = ["installing", "install-failed"].includes(a.status) || (a.kind !== "web" && ["crashed", "crashloop"].includes(a.status));
  if (look && a.has_window) return Shell.open("log/" + a.id, { from });
  if (["install-failed", "not-installed"].includes(a.status)) return install(a.catalog);
  return Shell.open("app/" + a.id, { from });
}

const act = (a, action) => attempt(() => api("POST", `/api/apps/${a.id}/action`, { action }));

/* Installs run in the background; the button and the icon show progress and
 * tapping either shows the log. Only installers that ask something open it
 * by themselves. */
async function install(catalogId) {
  const r = await attempt(() => api("POST", `/api/store/${catalogId}/install`));
  if (r?.interactive && await known(r.id)) Shell.open("log/" + r.id);
}
/* A new app takes a moment to arrive over the live connection. */
const known = (id) => new Promise((done) => {
  if (S.app(id)) return done(true);
  const off = on("apps", () => { if (S.app(id)) finish(true); });
  const timer = setTimeout(() => finish(false), 4000);
  function finish(found) { off(); clearTimeout(timer); done(found); }
});
/* Say when an install is done, wherever you are by then. */
{
  let before = new Map();
  on("apps", () => {
    for (const a of S.apps) {
      if (before.get(a.id) !== "installing" || a.status === "installing") continue;
      if (a.status === "install-failed") toast(a.name + " couldn't be installed", true);
      else if (a.status === "created") toast(a.name + " is ready");
    }
    before = new Map(S.apps.map((a) => [a.id, a.status]));
  });
}

async function removeApp(a) {
  const entry = a.catalog && (await store()).find((e) => e.id === a.catalog);
  const text = a.catalog
    ? `This deletes the app and its settings. ${entry?.keeps || ""}`
    : "This stops it and takes it off your home screen. Its files stay where they are.";
  if (!(await ask({ title: `Remove ${a.name}?`, text, yes: "Remove", danger: true }))) return;
  for (const w of Shell.wins.filter((w) => w.id === a.id)) Shell.close(w);
  if (await attempt(() => api("DELETE", "/api/apps/" + a.id))) toast(a.name + " was removed");
}

async function whyItFailed(a) {
  const text = await attempt(() => api("GET", `/api/apps/${a.id}/crash`));
  if (text == null) return;
  const pre = h("pre.output", { tabindex: "0" }, text.trim() || "It printed nothing.");
  sheet({ title: "What happened", sub: `The last thing ${a.name} printed. ${describe(a)}.`, wide: true, body: pre,
    foot: [h("button", { onclick: () => copyText(text) }, icon("copy"), "Copy"),
      a.has_window && h("button", { onclick: () => Shell.open("log/" + a.id) }, icon("terminal"), "Open terminal")] });
  pre.scrollTop = pre.scrollHeight;
}

/* What can be done with an app right now; the same everywhere. */
function appItems(a, { log, home } = {}) {
  if (!a) return [];
  const up = isUp(a), busy = a.status === "installing", broken = ["install-failed", "not-installed"].includes(a.status);
  return [
    home && !busy && !broken && ["open", "Open", () => launch(a)],
    !log && a.has_window && (a.kind === "web" || busy || !up) && ["terminal", busy ? "Show progress" : "Show output", () => Shell.open("log/" + a.id)],
    log && a.kind === "web" && up && ["globe", "Open its page", () => Shell.open("app/" + a.id)],
    isDown(a) && a.has_crash_log && ["alert", "What happened?", () => whyItFailed(a)],
    null,
    !up && !busy && !broken && ["play", "Start", () => act(a, "start")],
    up && ["restart", "Restart", () => act(a, "restart")],
    (up || busy) && ["stop", "Stop", () => act(a, "stop")],
    broken && ["restart", "Install again", () => install(a.catalog)],
    null,
    a.catalog && !busy && !broken && ["store", a.update ? "Update" : "Reinstall", () => install(a.catalog)],
    ["edit", "Edit…", () => editApp(a)],
    home && ["grid", "Arrange icons", () => Home.edit(true)],
    ["trash", "Remove…", () => removeApp(a), { danger: true }],
  ].filter((x) => x !== false && x !== undefined);
}
const appHead = (a) => h("div.menuhead", tile(a), h("div", h("b", a.name), h("small", describe(a))));
const appMenu = (at, a) => menu(at, appItems(a, { home: true }), appHead(a));

/* ---------- home ---------- */

const Home = {
  editing: false, cols: 4, rows: 5, dragging: null,

  start() {
    $("#dock").append(...Object.entries(SYSTEM).map(([key, s]) =>
      h("button.app", { onclick: (e) => Shell.open(key, { from: e.currentTarget.querySelector(".tile") }) },
        h("span.face", tile(s)), h("span.name", s.name))));
    $("#server").addEventListener("click", () => (this.editing ? this.edit(false) : Shell.open("tasks")));
    $("#pages").addEventListener("scroll", () => this.dots(), { passive: true });
    $("#home").addEventListener("contextmenu", (e) => {
      if (e.target.closest("#pages") && !e.target.closest(".app") && S.apps.length) { e.preventDefault(); this.background(e); }
    });
    on("apps", () => this.draw());
    on("live", () => this.card());
    on("stats", () => this.card());
    on("resize", () => { if (this.measure()) this.draw(); });
    on("home", () => { this.feed(true); this.draw(); });
    this.measure();
    this.draw();
  },
  feed(yes) { Live.want("home", yes ? { sys: true } : null); },
  background(e) {
    menu({ x: e.clientX, y: e.clientY }, [
      ["plus", "Add an app…", () => editApp()],
      ["grid", "Arrange icons", () => this.edit(true)],
      ["settings", "Change wallpaper", () => Shell.open("settings")],
    ]);
  },

  /* How many icons fit. Returns whether that changed. */
  measure() {
    const p = $("#pages"), w = p.clientWidth, hgt = p.clientHeight;
    if (!w || !hgt) return false;
    const cols = Math.min(8, Math.max(4, Math.floor(w / 104))), rows = Math.max(1, Math.floor(hgt / 100));
    const changed = cols !== this.cols || rows !== this.rows;
    this.cols = cols;
    this.rows = rows;
    return changed;
  },
  order() {
    const pos = new Map((this.pending || S.settings.home || []).map((id, i) => [id, i]));
    return S.apps.map((a, i) => [a, pos.get(a.id) ?? 1000 + i]).sort((x, y) => x[1] - y[1]).map((x) => x[0]);
  },

  draw() {
    document.documentElement.dataset.wallpaper = S.settings.wallpaper in WALLPAPERS ? S.settings.wallpaper : "dusk";
    tint();
    if (Shell.active) return; // drawn when home comes back
    this.card();
    this.notices();
    this.measure();
    const apps = this.order(), per = this.cols * this.rows, pages = [];
    for (let i = 0; i < apps.length; i += per) pages.push(apps.slice(i, i + per));
    if (!pages.length) pages.push([]);
    const box = $("#pages");
    box.style.setProperty("--cols", this.cols);
    this.icons ||= new Map();
    keyed(box, pages.map((list, n) => ({ list, n })), (p) => p.n, () => h("div.page"), (el, { list }) => {
      if (S.loaded && !apps.length) return el.replaceChildren(this.empty()), void (el.known = null);
      if (!el.known) el.replaceChildren();
      keyed(el, list, (a) => a.id, (a) => this.icons.get(a.id) || this.icon(a), (b, a) => this.paint(b, a));
    });
    for (const id of this.icons.keys()) if (!S.app(id)) this.icons.delete(id);
    this.dots();
  },
  empty() {
    return h("div.welcome", h("h2", "Your home screen is empty"),
      h("p", "Get something from the Store, or put your own bot, script or server here."),
      h("div.row", h("button.primary", { onclick: () => Shell.open("store") }, icon("store"), "Open the Store"),
        h("button.quiet", { onclick: () => editApp() }, icon("plus"), "Add your own")));
  },

  icon(a) {
    const b = h("button.app", { "data-id": a.id }, h("span.face"), h("span.name"));
    const app = () => S.app(b.dataset.id);
    // held: the menu came up by holding, so lifting the finger isn't a tap.
    let hold = 0, held = false, x = 0, y = 0;
    const options = () => { if (!layers.length && !this.editing) appMenu(b.querySelector(".tile"), app()); };
    b.addEventListener("pointerdown", (e) => {
      held = false;
      if (e.button) return;
      x = e.clientX; y = e.clientY;
      if (this.editing) return this.grab(b, e);
      hold = setTimeout(() => { held = true; navigator.vibrate?.(12); options(); }, 430);
    });
    b.addEventListener("pointermove", (e) => { if (Math.hypot(e.clientX - x, e.clientY - y) > 9) clearTimeout(hold); });
    for (const end of ["pointerup", "pointercancel", "pointerleave"]) b.addEventListener(end, () => clearTimeout(hold));
    b.addEventListener("contextmenu", (e) => {
      e.preventDefault();
      clearTimeout(hold);
      held ||= e.pointerType === "touch";
      options();
    });
    b.addEventListener("click", (e) => {
      if (held) { held = false; return; }
      if (!this.editing) return launch(app(), b.querySelector(".tile"));
      if (e.target.closest(".minus")) removeApp(app());
    });
    this.icons.set(a.id, b);
    return b;
  },
  paint(b, a) {
    const look = [a.name, a.icon, a.color].join("|");
    if (b.look !== look) {
      b.look = look;
      b.querySelector(".face").replaceChildren(tile(a), h("i.dot"), h("span.badge"), h("span.minus", icon("minus")));
      b.querySelector(".name").textContent = a.name;
    }
    const badge = b.querySelector(".badge"), kind = a.status === "installing" ? "work" : isDown(a) ? (a.status === "killed" ? "warn" : "bad") : "";
    if (badge.dataset.kind !== kind) {
      badge.dataset.kind = kind;
      badge.textContent = kind && kind !== "work" ? "!" : "";
    }
    b.classList.toggle("up", isUp(a));
    b.setAttribute("aria-label", `${a.name}. ${describe(a)}.`);
  },
  dots() {
    const p = $("#pages"), n = p.children.length, i = Math.round(p.scrollLeft / Math.max(1, p.clientWidth)), d = $("#dots");
    d.hidden = n < 2;
    if (d.children.length !== n) d.replaceChildren(...Array.from({ length: n }, () => h("i")));
    [...d.children].forEach((x, k) => x.classList.toggle("on", k === i));
  },

  /* The card on top: which machine this is and how it's doing. */
  card() {
    if (Shell.active) return;
    const el = $("#server"), up = S.apps.filter(isUp).length, sys = S.sys;
    if (this.editing) {
      el.className = "glass done";
      return el.replaceChildren(h("span", "Drag icons to arrange them"), h("b", "Done"));
    }
    el.className = "glass";
    const meter = (label, used, total, text) => total > 0 && h("span.meter", { title: `${label}: ${text}` },
      h("small", label), h("i", { style: { "--p": Math.round((100 * used) / total) + "%" } }), h("small", text));
    el.replaceChildren(
      h("span.who", h("b", S.host.name || "phoned"),
        h("span", S.loaded ? (up ? plural(up, "app") + " running" : "Nothing running") : "")),
      h("span.link", h("i"), S.live ? (S.rtt != null ? S.rtt + " ms" : "Connected") : App.away ? "Offline" : S.loaded ? "Reconnecting" : "Connecting"),
      ...[sys && h("span.meters",
        meter("Memory", sys.mem_total - sys.mem_free, sys.mem_total, bytes(sys.mem_free) + " free"),
        meter("Storage", sys.disk_total - sys.disk_free, sys.disk_total, bytes(sys.disk_free) + " free"),
        sys.battery != null && meter("Battery", sys.battery, 100, sys.battery + "%" + (sys.charging ? ", charging" : "")))].filter(Boolean));
  },

  /* Things that need a person, one card each. */
  notices() {
    const gone = (this.dismissed ||= new Set()), key = (a) => a.id + a.status + a.started_at;
    const some = (l) => (l.length > 3 ? `${l[0]}, ${l[1]} and ${l.length - 2} more` : l.join(", "));
    const list = [], killed = S.apps.filter((a) => a.status === "killed" && !gone.has(key(a)));
    if (killed.length) {
      list.push({ id: "killed", kind: "warn", apps: killed,
        text: killed.length === 1 ? `${killed[0].name} was closed` : `${killed.length} apps were closed`,
        more: killed.length === 1 ? `By ${S.host.android ? "Android" : "the system"} or a restart` : some(killed.map((a) => a.name)),
        yes: "Start again", go: () => attempt(() => api("POST", "/api/restart-killed")) });
    }
    for (const a of S.apps.filter((a) => ["crashloop", "install-failed"].includes(a.status) && !gone.has(key(a))).slice(0, 2)) {
      list.push({ id: a.id, kind: "bad", apps: [a], text: a.status === "crashloop" ? `${a.name} keeps crashing` : `${a.name} couldn't be installed`, more: "", yes: "What happened?", go: () => whyItFailed(a) });
    }
    list.unshift(...App.notes());
    keyed($("#notes"), list, (n) => n.id + n.text + n.more, (n) => h("div.note." + n.kind,
      n.apps?.length === 1 && tile(n.apps[0]), h("div", h("b", n.text), n.more && h("small", n.more)),
      h("button", { onclick: n.go }, n.yes),
      (n.apps || n.hide) && h("button.round", { "aria-label": "Dismiss", onclick: () => { n.hide?.(); n.apps?.forEach((a) => gone.add(key(a))); this.notices(); } }, icon("close"))));
  },

  /* --- arranging --- */

  edit(yes) {
    if (Shell.active) Shell.home();
    this.editing = yes;
    $("#home").classList.toggle("editing", yes);
    this.draw();
  },
  grab(b, e) {
    if (e.target.closest(".minus")) return;
    e.preventDefault();
    const box = $("#pages"), start = b.getBoundingClientRect(), dx = e.clientX - start.left, dy = e.clientY - start.top;
    const ghost = b.cloneNode(true), os = $("#os").getBoundingClientRect();
    ghost.classList.add("ghost");
    ghost.style.width = start.width + "px";
    let order = this.order().map((a) => a.id), flip = 0, last = e;
    const id = b.dataset.id;
    const place = () => { ghost.style.transform = `translate(${last.clientX - dx - os.left}px,${last.clientY - dy - os.top}px) scale(1.08)`; };
    place();
    $("#os").append(ghost);
    b.classList.add("lifted");
    const settle = () => {
      const r = box.getBoundingClientRect(), page = Math.round(box.scrollLeft / r.width);
      const grid = box.children[page]?.getBoundingClientRect();
      if (!grid) return;
      const cx = last.clientX - dx + start.width / 2 - grid.left, cy = last.clientY - dy + start.height / 2 - grid.top;
      const col = Math.min(this.cols - 1, Math.max(0, Math.floor((cx / grid.width) * this.cols)));
      const row = Math.min(this.rows - 1, Math.max(0, Math.floor(cy / start.height)));
      const to = Math.min(order.length - 1, page * this.cols * this.rows + row * this.cols + col);
      if (order.indexOf(id) === to) return;
      order = order.filter((x) => x !== id);
      order.splice(to, 0, id);
      this.pending = order;
      this.shuffle();
    };
    const move = (ev) => {
      last = ev;
      place();
      settle();
      // Resting at the edge turns the page.
      const r = box.getBoundingClientRect(), edge = ev.clientX < r.left + 26 ? -1 : ev.clientX > r.right - 26 ? 1 : 0;
      if (!edge) { clearInterval(flip); flip = 0; }
      else if (!flip) flip = setInterval(() => { box.scrollBy({ left: edge * r.width, behavior: "smooth" }); setTimeout(settle, 400); }, 650);
    };
    const drop = () => {
      removeEventListener("pointermove", move);
      removeEventListener("pointerup", drop);
      removeEventListener("pointercancel", drop);
      clearInterval(flip);
      ghost.remove();
      b.classList.remove("lifted");
      if (this.pending) {
        S.settings = { ...S.settings, home: this.pending };
        attempt(() => api("PATCH", "/api/settings", { home: this.pending })).then(() => { this.pending = null; });
      }
    };
    addEventListener("pointermove", move);
    addEventListener("pointerup", drop);
    addEventListener("pointercancel", drop);
  },
  /* Redraw with every icon gliding to its new place. */
  shuffle() {
    const was = new Map([...this.icons.values()].map((el) => [el, el.getBoundingClientRect()]));
    this.draw();
    if (matchMedia("(prefers-reduced-motion: reduce)").matches) return;
    for (const [el, r] of was) {
      const n = el.getBoundingClientRect();
      if (r.width && n.width && (r.left !== n.left || r.top !== n.top))
        el.animate([{ transform: `translate(${r.left - n.left}px,${r.top - n.top}px)` }, { transform: "none" }], { duration: 180, easing: "ease-out" });
    }
  },
};
