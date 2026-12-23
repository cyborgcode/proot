/* phoned web UI — plain scripts, no build step. core.js holds what every
 * other file uses: element building, icons, the API, the live connection,
 * sheets, menus and toasts. */
"use strict";

/* ---------- elements ---------- */

const $ = (sel) => document.querySelector(sel);

/* h("button.primary", {onclick: fn, title: "x"}, "text", child, …)
 * Text always goes in as text, so app names and program output can't
 * smuggle in markup. */
function h(spec, ...rest) {
  const [tag, ...classes] = spec.split(".");
  const el = document.createElement(tag || "div");
  if (classes.length) el.className = classes.join(" ");
  if (rest[0] && Object.getPrototypeOf(rest[0]) === Object.prototype) {
    for (const [k, v] of Object.entries(rest.shift())) {
      if (v == null || v === false) continue;
      if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
      else if (k === "style") for (const [p, x] of Object.entries(v)) el.style.setProperty(p, x);
      else if (k === "value" || k === "checked") el[k] = v;
      else el.setAttribute(k, v === true ? "" : v);
    }
  }
  el.append(...rest.flat(9).filter((x) => x != null && x !== false));
  return el;
}

/* 24px line icons. */
const GLYPHS = {
  terminal: '<path d="m5 8 4 4-4 4M12.5 16.5H19"/>',
  store: '<path d="M4.5 9.5h15l-1 9a2 2 0 0 1-2 1.8h-9a2 2 0 0 1-2-1.8zM8.5 9.5V8a3.5 3.5 0 0 1 7 0v1.5"/>',
  tasks: '<path d="M3.5 12.5h4l2.5-7 4 13 2.5-6h4"/>',
  settings: '<path d="M4 7.5h9M17 7.5h3M4 16.5h3M11 16.5h9"/><circle cx="15" cy="7.5" r="2"/><circle cx="9" cy="16.5" r="2"/>',
  folder: '<path d="M3.5 7.5a2 2 0 0 1 2-2h4l2 2.5h7a2 2 0 0 1 2 2v7a2 2 0 0 1-2 2h-13a2 2 0 0 1-2-2z"/>',
  code: '<path d="m8 7.5-4.5 4.5L8 16.5M16 7.5l4.5 4.5-4.5 4.5M13.5 5.5l-3 13"/>',
  notebook: '<path d="M7 3.5h10a2 2 0 0 1 2 2v13a2 2 0 0 1-2 2H7zM7 3.5v17M4.5 8H7M4.5 12H7M4.5 16H7M10.5 8.5h5M10.5 12h5"/>',
  note: '<path d="M5 5.5a2 2 0 0 1 2-2h10a2 2 0 0 1 2 2V14l-5.5 6.5H7a2 2 0 0 1-2-2zM19 14h-3.500a2 2 0 0 0-2 2v4.500M8.500 8.500h7M8.500 12h4"/>',
  music: '<path d="M9 17.500V6l10-2v11.500"/><circle cx="6.500" cy="17.500" r="2.500"/><circle cx="16.500" cy="15.500" r="2.500"/>',
  sync: '<path d="M19.500 10A7.500 7.500 0 0 0 6 7.500L4.500 9M4.500 5v4h4M4.500 14A7.500 7.500 0 0 0 18 16.500l1.500-1.500M19.500 19v-4h-4"/>',
  flow: '<rect x="3.500" y="4.500" width="6.500" height="5" rx="1.500"/><rect x="14" y="14.500" width="6.500" height="5" rx="1.500"/><path d="M10 7h3a2 2 0 0 1 2 2v3.500a2 2 0 0 0 2 2M3.500 17H10"/>',
  spark: '<path d="M12 3.500v17M3.500 12h17M6 6l12 12M18 6 6 18"/>',
  gauge: '<path d="M4 17a8.500 8.500 0 1 1 16 0M12 15.500l4-5.500"/><circle cx="12" cy="15.500" r="1.200"/>',
  columns: '<rect x="3.500" y="4.500" width="17" height="15" rx="2"/><path d="M12 4.500v15M6.500 9h2.500M6.500 12.500h2.500M15 9h2.500M15 12.500h2.500"/>',
  chat: '<path d="M20 11.500a7.500 7 0 0 1-11 6.200L4.500 19l1.300-4A7.500 7 0 1 1 20 11.500z"/>',
  phone: '<path d="M8.500 4.500H6A1.500 1.500 0 0 0 4.500 6 13.500 13.500 0 0 0 18 19.500a1.500 1.500 0 0 0 1.500-1.500v-2.700l-4-1.600-1.600 2a11 11 0 0 1-5.600-5.600l2-1.600z"/>',
  globe: '<circle cx="12" cy="12" r="8.500"/><path d="M3.500 12h17M12 3.500c5 5 5 12 0 17M12 3.500c-5 5-5 12 0 17"/>',
  gear: '<path d="M12 3.500v3M12 17.500v3M3.500 12h3M17.500 12h3M6 6l2.100 2.100M15.900 15.900 18 18M18 6l-2.100 2.100M8.100 15.900 6 18"/><circle cx="12" cy="12" r="4"/>',
  home: '<circle cx="12" cy="12" r="7.500"/>',
  recents: '<rect x="5" y="5" width="14" height="14" rx="3.500"/>',
  more: '<g fill="currentColor" stroke="none"><circle cx="12" cy="5.500" r="1.600"/><circle cx="12" cy="12" r="1.600"/><circle cx="12" cy="18.500" r="1.600"/></g>',
  open: '<path d="M13.500 4.500h6v6M19.500 4.500l-9 9M17 14v3.500a2 2 0 0 1-2 2H6.500a2 2 0 0 1-2-2V9a2 2 0 0 1 2-2H10"/>',
  play: '<path d="M8 5.500v13l10.500-6.500z"/>',
  stop: '<rect x="6.500" y="6.500" width="11" height="11" rx="2"/>',
  restart: '<path d="M19 12a7 7 0 1 1-2.200-5.100L19 9M19 4.500V9h-4.500"/>',
  edit: '<path d="m4.500 19.500 1-4L16 5a2.100 2.100 0 0 1 3 3L8.500 18.500zM14.500 6.500l3 3"/>',
  trash: '<path d="M4.500 7h15M9.500 7V4.500h5V7M6.500 7l1 12.500h9l1-12.500M10 10.500v5.500M14 10.500v5.500"/>',
  plus: '<path d="M12 5v14M5 12h14"/>',
  minus: '<path d="M6 12h12"/>',
  close: '<path d="m6.500 6.500 11 11M17.500 6.500l-11 11"/>',
  check: '<path d="m5 12.500 4.500 4.500L19 7.500"/>',
  next: '<path d="m9.500 6 6 6-6 6"/>',
  grid: '<rect x="4.500" y="4.500" width="6" height="6" rx="1.500"/><rect x="13.500" y="4.500" width="6" height="6" rx="1.500"/><rect x="4.500" y="13.500" width="6" height="6" rx="1.500"/><rect x="13.500" y="13.500" width="6" height="6" rx="1.500"/>',
  copy: '<rect x="8.500" y="8.500" width="11" height="11" rx="2"/><path d="M15.500 8.500v-2a2 2 0 0 0-2-2h-7a2 2 0 0 0-2 2v7a2 2 0 0 0 2 2h2"/>',
  paste: '<path d="M9 5.500H7a2 2 0 0 0-2 2v10.500a2 2 0 0 0 2 2h10a2 2 0 0 0 2-2V7.500a2 2 0 0 0-2-2h-2"/><rect x="9" y="3.500" width="6" height="4" rx="1.200"/>',
  text: '<path d="M5 7V5.500h14V7M12 5.500v13M9 18.500h6"/>',
  alert: '<path d="M12 4 3.500 19h17zM12 10v4M12 16.500v.1"/>',
  bell: '<path d="M6.500 16.500V11a5.500 5.500 0 0 1 11 0v5.500l1.500 1.500H5zM10.500 20.500h3"/>',
  full: '<path d="M4.500 9V4.500H9M15 4.500h4.500V9M19.500 15v4.500H15M9 19.500H4.500V15"/>',
  search: '<circle cx="10.500" cy="10.500" r="6"/><path d="m15 15 4.500 4.500"/>',
  signout: '<path d="M10 4.500H6.500a2 2 0 0 0-2 2v11a2 2 0 0 0 2 2H10M14.500 8l4 4-4 4M18.500 12H9.500"/>',
};
function icon(name) {
  const t = document.createElement("template");
  t.innerHTML = `<svg class="i" viewBox="0 0 24 24" aria-hidden="true">${GLYPHS[name] || GLYPHS.gear}</svg>`;
  return t.content.firstChild;
}

/* What an app looks like everywhere: a colored tile with a glyph, an emoji,
 * or its initials. */
const PALETTE = ["#2f73e0", "#1f9d76", "#c2447d", "#d9692c", "#7a4fd0", "#1689b5", "#a8322d", "#5a6b86"];
function colorFor(name) {
  let n = 0;
  for (const c of name || "?") n = (n * 31 + c.codePointAt(0)) >>> 0;
  return PALETTE[n % PALETTE.length];
}
function tile(app) {
  const el = h("span.tile", { style: { "--c": app.color || colorFor(app.name) }, "aria-hidden": "true" });
  if (GLYPHS[app.icon]) el.append(icon(app.icon));
  else if (app.icon) el.append(h("b.emoji", [...app.icon].slice(0, 4).join("")));
  else {
    const words = (app.name || "?").split(/[^\p{L}\p{N}]+/u).filter(Boolean);
    el.append(h("b", (words.length > 1 ? words[0][0] + words[1][0] : (words[0] || "?").slice(0, 2)).toUpperCase()));
  }
  return el;
}

/* ---------- what we know ---------- */

const S = {
  apps: [], windows: [], settings: {}, host: {}, stats: {}, sys: null, store: null,
  live: false, // connected and up to date
  loaded: false, // we have something to show, even if old
  rtt: null,
  app: (id) => S.apps.find((a) => a.id === id),
};

/* emit("apps") tells everyone who asked with on("apps", fn). */
const listeners = {};
const on = (what, fn) => { (listeners[what] ||= new Set()).add(fn); return () => listeners[what].delete(fn); };
const emit = (what) => { for (const fn of listeners[what] || []) fn(); };

const saved = {
  get: (k) => { try { return localStorage.getItem("phoned_" + k); } catch { return null; } },
  set: (k, v) => { try { v == null ? localStorage.removeItem("phoned_" + k) : localStorage.setItem("phoned_" + k, v); } catch {} },
};

/* ---------- API ---------- */

let token = "";
const wsURL = (path) => `${location.protocol === "https:" ? "wss" : "ws"}://${location.host}${path}`;

async function api(method, path, body) {
  let res;
  try {
    res = await fetch(path, {
      method,
      headers: { Authorization: "Bearer " + token, ...(body && { "Content-Type": "application/json" }) },
      body: body && JSON.stringify(body),
    });
  } catch {
    throw new Error("Can't reach your server right now.");
  }
  if (res.status === 401) { lock(); throw new Error("That token isn't right."); }
  const data = (res.headers.get("Content-Type") || "").includes("json") ? await res.json() : await res.text();
  if (!res.ok) throw new Error(sentence(data.error || res.statusText));
  return data;
}
/* attempt(fn) runs fn and shows what went wrong, if anything did. */
async function attempt(fn) {
  try { return await fn(); } catch (e) { toast(e.message, true); }
}
const sentence = (s) => s ? s[0].toUpperCase() + s.slice(1) + (/[.!?]$/.test(s) ? "" : ".") : "";

/* ---------- live connection ---------- */

const Live = {
  ws: null, tries: 0, timer: 0, wants: {}, pingAt: 0,

  start() {
    this.connect();
    if (this.started) return;
    this.started = true;
    setInterval(() => this.ping(), 15000);
    // Coming back to the tab or the network: don't wait for a timer.
    const now = () => {
      if (document.hidden || !token) return;
      if (this.ws?.readyState === 1) this.ping(); else this.connect();
    };
    document.addEventListener("visibilitychange", now);
    addEventListener("online", now);
    addEventListener("pageshow", now);
  },
  connect() {
    clearTimeout(this.timer);
    if (this.ws && this.ws.readyState < 2) return;
    const ws = this.ws = new WebSocket(wsURL(`/api/events?cols=${Term.columns()}&token=${token}`));
    ws.onopen = () => {
      this.tries = 0; this.pingAt = 0;
      this.sendWants(); this.ping();
      setTimeout(() => this.ping(), 1500); // the first one competes with loading the page
    };
    ws.onmessage = (e) => this.take(JSON.parse(e.data), e.data);
    ws.onclose = () => {
      if (ws !== this.ws) return;
      this.set(false);
      // A refused connection looks the same as a wrong token; ask which.
      if (this.tries === 1) api("GET", "/api/settings").catch(() => {});
      if (token) this.timer = setTimeout(() => this.connect(), Math.min(8000, 250 * 2 ** this.tries++));
    };
  },
  /* A socket can look open long after the network under it is gone. */
  ping() {
    if (this.ws?.readyState !== 1) return;
    if (this.pingAt && performance.now() - this.pingAt > 6000) return this.drop();
    if (this.pingAt) return;
    this.pingAt = performance.now();
    this.ws.send(JSON.stringify({ t: "ping", n: 1 }));
    setTimeout(() => { if (this.pingAt && performance.now() - this.pingAt > 5900) this.drop(); }, 6000);
  },
  drop() {
    const ws = this.ws;
    this.pingAt = 0;
    this.ws = null;
    if (ws) { ws.onclose = null; ws.close(); }
    this.set(false);
    this.connect();
    emit("drop"); // other connections are likely gone too
  },
  set(live) {
    if (S.live === live) return;
    S.live = live;
    document.documentElement.classList.toggle("offline", !live);
    emit("live");
  },
  take(m, raw) {
    switch (m.t) {
      case "state":
        // phoned was updated, and this page belongs to the old one.
        if (this.page && this.page !== m.page) return location.reload();
        this.page = m.page;
        S.apps = m.apps || []; S.settings = m.settings || {}; S.host = m.host || {};
        S.loaded = true;
        this.set(true);
        saved.set("state", raw);
        if (saved.get("updating") === S.host.version) { saved.set("updating", null); toast(`phoned ${S.host.version} is running`); }
        emit("apps");
        break;
      case "stats": S.stats = m.apps || {}; S.sys = m.sys; emit("stats"); break;
      case "sys": S.sys = m.sys; emit("stats"); break;
      case "windows": S.windows = m.list || []; emit("windows"); break;
      case "pong": S.rtt = Math.round(performance.now() - this.pingAt); this.pingAt = 0; emit("live"); break;
      case "error": toast(sentence(m.error), true); break;
    }
  },
  /* want("tasks", {stats: true}) asks for a feed until want("tasks"). */
  want(who, what) {
    if (what) this.wants[who] = what; else delete this.wants[who];
    this.sendWants();
  },
  sendWants() {
    const all = Object.assign({}, ...Object.values(this.wants));
    if (this.ws?.readyState === 1) this.ws.send(JSON.stringify({ t: "want", ...all }));
  },
};

/* ---------- overlays ---------- */

/* Everything that covers the screen goes through layer(): Escape, the back
 * gesture and tapping outside all close the top one. */
const layers = [];
function layer(el, { onclose, scrim = true } = {}) {
  const wrap = h("div.layer" + (scrim ? ".scrim" : ""), el);
  const l = {
    el: wrap,
    close(result) {
      const i = layers.indexOf(l);
      if (i < 0) return;
      layers.splice(i, 1);
      wrap.classList.add("closing");
      setTimeout(() => wrap.remove(), 160);
      onclose?.(result);
      l.before?.focus?.({ preventScroll: true });
    },
    before: document.activeElement,
  };
  // Only a tap that both starts and ends on the layer counts. Closing as the
  // finger lands would have it lift from what is behind, and open that; and a
  // finger already down (holding an icon brings up its menu) mustn't press
  // whatever appears under it.
  let began = null;
  wrap.addEventListener("pointerdown", (e) => {
    began = e.target;
    if (began !== wrap) return;
    e.preventDefault();
    if (e.button && !scrim) l.close(); // right-clicking the next icon is fine
  });
  wrap.addEventListener("click", (e) => {
    if (e.detail && !began) { e.stopPropagation(); e.preventDefault(); }
    else if (e.target === wrap && began === wrap) l.close();
  }, true);
  layers.push(l);
  $("#overlay").append(wrap);
  return l;
}
addEventListener("keydown", (e) => {
  if (e.key === "Escape" && layers.length) { e.preventDefault(); e.stopPropagation(); layers.at(-1).close(); }
}, true);

/* sheet({title, body, foot}) slides up from the bottom, or floats in the
 * middle on big screens. */
function sheet({ title, sub, body, foot, wide, onclose }) {
  const l = layer(h("div.sheet" + (wide ? ".wide" : ""), { role: "dialog", "aria-modal": "true", "aria-label": title },
    h("header", h("div", h("h2", title), sub && h("p", sub)),
      h("button.round", { "aria-label": "Close", onclick: () => l.close() }, icon("close"))),
    h("div.body", body), foot && h("footer", foot)), { onclose });
  return l;
}

/* ask() is confirm() that fits in. Resolves true or false. */
function ask({ title, text, yes, danger }) {
  return new Promise((done) => {
    const l = layer(h("div.dialog", { role: "alertdialog", "aria-modal": "true", "aria-label": title },
      h("h2", title), h("p", text),
      h("div.row", h("button", { onclick: () => l.close(false) }, "Cancel"),
        h("button" + (danger ? ".danger" : ".primary"), { onclick: () => l.close(true) }, yes))),
      { onclose: (r) => done(r === true) });
    l.el.querySelector(".row button").focus();
  });
}

/* menu(anchor, items) pops up next to an element or a point. An item is
 * [icon, label, action, {danger}], null for a divider. */
function menu(at, items, head) {
  const list = h("div.menu", { role: "menu" }, head,
    items.filter((x, i, a) => x || (a[i - 1] && a[i + 1])).map((it) => it
      ? h("button" + (it[3]?.danger ? ".danger" : ""), { role: "menuitem", onclick: () => { l.close(); it[2](); } }, icon(it[0]), it[1])
      : h("hr")));
  const l = layer(list, { scrim: false });
  const r = at.getBoundingClientRect ? at.getBoundingClientRect() : { left: at.x, right: at.x, top: at.y, bottom: at.y };
  const os = $("#os").getBoundingClientRect(), gap = 8;
  const m = { width: list.offsetWidth, height: list.offsetHeight }; // not its rectangle: it's still growing
  let x = Math.min(Math.max((r.left + r.right) / 2 - m.width / 2, os.left + gap), os.right - m.width - gap);
  let y = r.bottom + gap + m.height <= os.bottom - gap ? r.bottom + gap : r.top - gap - m.height;
  y = Math.min(Math.max(y, os.top + gap), Math.max(os.top + gap, os.bottom - m.height - gap));
  list.style.left = x - os.left + "px";
  list.style.top = y - os.top + "px";
  list.style.transformOrigin = `${(r.left + r.right) / 2 - x}px ${y > r.top ? "0" : "100%"}`;
  list.addEventListener("keydown", (e) => {
    const b = [...list.querySelectorAll("button")], i = b.indexOf(document.activeElement);
    const go = { ArrowDown: i + 1, ArrowUp: i - 1, Home: 0, End: -1 }[e.key];
    if (go != null) { e.preventDefault(); b.at(go % b.length).focus(); }
  });
  list.querySelector("button")?.focus({ preventScroll: true });
  return l;
}

function toast(text, bad) {
  const el = h("div.toast" + (bad ? ".bad" : ""), text);
  $("#toasts").append(el);
  setTimeout(() => { el.classList.add("closing"); setTimeout(() => el.remove(), 200); }, bad ? 6000 : 2500);
}

/* The clipboard API only exists on secure pages, and phoned usually isn't
 * one (it's reached over a private network), so fall back to the old way. */
async function copyText(text) {
  try {
    if (!navigator.clipboard) throw 0;
    await navigator.clipboard.writeText(text);
  } catch {
    const t = h("textarea.offscreen", { value: text, readonly: true });
    document.body.append(t);
    t.select();
    const ok = document.execCommand("copy");
    t.remove();
    if (!ok) return toast("Your browser didn't allow copying.", true);
  }
  toast("Copied");
}

/* ---------- words ---------- */

const plural = (n, one, many) => `${n} ${n === 1 ? one : many || one + "s"}`;
function bytes(b) {
  if (b >= 2 ** 40) return (b / 2 ** 40).toFixed(1) + " TB";
  if (b >= 2 ** 30) return (b / 2 ** 30).toFixed(b >= 10 * 2 ** 30 ? 0 : 1) + " GB";
  if (b >= 2 ** 20) return Math.round(b / 2 ** 20) + " MB";
  return Math.round(b / 1024) + " KB";
}
function span(ms) {
  const s = Math.max(0, Math.round(ms / 1000));
  if (s < 90) return plural(s, "second");
  if (s < 5400) return plural(Math.round(s / 60), "minute");
  if (s < 172800) return plural(Math.round(s / 3600), "hour");
  return plural(Math.round(s / 86400), "day");
}
function clock(iso) {
  const d = new Date(iso), day = 86400000, today = new Date().setHours(0, 0, 0, 0);
  const time = d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
  const n = Math.floor((new Date(d).setHours(0, 0, 0, 0) - today) / day + 0.5);
  if (n === 0) return "today at " + time;
  if (n === 1) return "tomorrow at " + time;
  if (n === -1) return "yesterday at " + time;
  return d.toLocaleDateString([], { weekday: "short", day: "numeric", month: "short" }) + " at " + time;
}

/* One line about how an app is doing. */
function describe(a) {
  const ago = a.ended_at ? span(Date.now() - new Date(a.ended_at)) + " ago" : "";
  switch (a.status) {
    case "running": return "Running for " + span(Date.now() - new Date(a.started_at)) + (a.restarts ? `, restarted ${plural(a.restarts, "time")}` : "");
    case "installing": return "Installing";
    case "install-failed": return "Couldn't be installed";
    case "not-installed": return "Not installed";
    case "crashed": return "Crashed " + ago + (a.signal ? ` (${a.signal})` : a.exit_code > 0 ? ` (code ${a.exit_code})` : "");
    case "crashloop": return "Keeps crashing, so it was stopped";
    case "killed": return S.host.android ? "Closed by Android or a restart" : "Closed by the system or a restart";
    case "exited": return "Finished " + ago;
    case "stopped": return "Stopped " + ago;
  }
  return "Not running";
}
const isDown = (a) => ["crashed", "crashloop", "killed", "install-failed"].includes(a.status);
const isUp = (a) => a.status === "running";
