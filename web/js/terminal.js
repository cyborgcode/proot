/* terminal.js — terminals. Term is one screen connected to one tmux window;
 * Views.terminal is the Terminal app with its tabs; Views.log shows what an
 * app prints. */
"use strict";

const COARSE = matchMedia("(pointer: coarse)").matches;

const TERM_THEME = {
  background: "#0a0d14", foreground: "#d9deea", cursor: "#8fb2ff", cursorAccent: "#0a0d14",
  selectionBackground: "#3a57a066",
  black: "#1d2433", red: "#ff7a7a", green: "#6fd49b", yellow: "#f2c066", blue: "#7aa5ff", magenta: "#d490e8", cyan: "#66cfd8", white: "#c9d0de",
  brightBlack: "#66718a", brightRed: "#ff9c9c", brightGreen: "#94e6b6", brightYellow: "#ffd68c", brightBlue: "#a1bfff", brightMagenta: "#e6b0f5", brightCyan: "#92e4eb", brightWhite: "#ffffff",
};

/* xterm.js is loaded the first time a terminal opens (it's prefetched). */
let xtermReady;
function loadXterm() {
  const script = (id) => new Promise((ok, no) => {
    document.head.append(h("script", { src: $("#" + id).getAttribute("href"), onload: ok, onerror: () => no(new Error("The terminal couldn't be loaded.")) }));
  });
  return xtermReady ||= (async () => {
    document.head.append(h("link", { rel: "stylesheet", href: $("#xterm-css").getAttribute("href") }));
    await script("xterm-js");
    // The GPU renderer is worth it on big screens. Phones have few cells
    // and flakier graphics drivers, so they keep the standard one.
    if (!COARSE) await script("webgl-js").catch(() => {});
  })().catch((e) => { xtermReady = null; throw e; });
}

const HISTORY = 5000;
const FONT = 'ui-monospace, "SF Mono", "Cascadia Mono", "Roboto Mono", "Noto Sans Mono", Menlo, Consolas, "DejaVu Sans Mono", monospace';
const fontSize = () => +(saved.get("termsize") || (COARSE ? 13 : 14));

class Term {
  /* where: "window=@5" or "app=id" */
  constructor(host, where, { onexit, focus } = {}) {
    Object.assign(this, { host, where, onexit, alt: false, stale: false, tries: 0, held: [], wantFocus: focus });
    this.box = h("div.term");
    this.note = h("div.termnote", { hidden: true });
    host.append(this.box, this.note);
    this.ready = loadXterm().then(() => this.build(), (e) => this.say(e.message));
    Term.all.add(this);
  }
  static all = new Set();
  /* How many columns a terminal has on this screen, without opening one.
   * The server gives new windows that width, or the first lines a program
   * prints would be out of sight as soon as a phone looks at them. */
  static columns() {
    const c = h("canvas").getContext("2d");
    c.font = `${fontSize()}px ${FONT}`;
    return Math.max(0, Math.floor((innerWidth - 2 * PAD) / c.measureText("W").width));
  }

  say(text, ...more) {
    this.note.hidden = !text;
    this.note.replaceChildren(...(text ? [h("span", text), ...more] : []));
  }

  build() {
    if (this.closed) return;
    const t = this.t = new Terminal({
      theme: TERM_THEME, fontSize: fontSize(), fontFamily: FONT, lineHeight: 1.15,
      cursorBlink: true, scrollback: HISTORY, macOptionIsMeta: true, allowProposedApi: true,
    });
    t.open(this.box);
    if (window.WebglAddon) {
      try {
        const gl = new WebglAddon.WebglAddon();
        gl.onContextLoss(() => gl.dispose());
        t.loadAddon(gl);
      } catch { /* no WebGL: the standard renderer does fine */ }
    }
    // tmux draws full screens itself. Without a second buffer our
    // scrollback stays reachable while it does.
    const swallow = (p) => [47, 1047, 1049].includes(p[0]);
    t.parser.registerCsiHandler({ prefix: "?", final: "h" }, swallow);
    t.parser.registerCsiHandler({ prefix: "?", final: "l" }, swallow);
    t.onData((d) => this.type(d));
    t.onBinary((d) => this.send(Uint8Array.from(d, (c) => c.charCodeAt(0))));
    t.attachCustomKeyEventHandler((e) => this.shortcut(e));
    t.attachCustomWheelEventHandler((e) => this.wheel(e));
    this.gestures();
    this.watch = new ResizeObserver(() => this.fit());
    this.watch.observe(this.box);
    this.fit();
    this.connect();
    if (this.wantFocus) t.focus();
  }

  /* --- connection --- */

  connect() {
    clearTimeout(this.timer);
    if (this.closed || !this.t) return;
    const ws = this.ws = new WebSocket(wsURL(`/api/term?${this.where}&cols=${this.t.cols}&rows=${this.t.rows}&token=${token}`));
    ws.binaryType = "arraybuffer";
    const size = this.t.cols + "x" + this.t.rows;
    let first = true;
    ws.onmessage = (e) => {
      if (typeof e.data === "string") {
        const m = JSON.parse(e.data);
        if (m.t === "exit") { this.ended = true; this.onexit?.(); }
        if (m.t === "error") this.say(m.error);
        return;
      }
      if (first) {
        first = false;
        this.tries = 0;
        this.t.reset();
        this.say();
        ws.drawn = true;
        // Catch up on what happened while it was connecting.
        if (size !== this.t.cols + "x" + this.t.rows) this.control({ t: "resize", cols: this.t.cols, rows: this.t.rows });
        const held = this.held.splice(0);
        if (Date.now() - this.heldSince < 10000) held.forEach((d) => ws.send(d));
      }
      const b = new Uint8Array(e.data);
      if (b[0] === 1) this.history(b[1] === 1, b.subarray(2));
      else { this.stale = true; this.t.write(b.subarray(1)); }
    };
    ws.onclose = () => {
      if (ws !== this.ws || this.closed || this.ended) return;
      if (this.tries > 5 && first) return this.say("This terminal is closed.");
      if (this.tries > 0) this.say("Reconnecting…");
      this.timer = setTimeout(() => this.connect(), Math.min(5000, 200 * 2 ** this.tries++));
    };
  }

  /* What's typed before there's a screen is kept for it, but not for so
   * long that nobody expects it anymore. */
  send(data) {
    if (typeof data === "string") data = new TextEncoder().encode(data);
    if (this.ws?.drawn && this.ws.readyState === 1) return this.ws.send(data);
    if (!this.held.length) this.heldSince = Date.now();
    this.held.push(data);
  }
  control(m) { if (this.ws?.readyState === 1) this.ws.send(JSON.stringify(m)); }

  /* --- size --- */

  fit() {
    const t = this.t, cell = t?._core._renderService?.dimensions.css.cell;
    if (!cell?.width || !this.box.clientWidth || this.box.closest(".carded")) return;
    const cols = Math.max(10, Math.floor((this.box.clientWidth - 2 * PAD) / cell.width));
    const rows = Math.max(3, Math.floor((this.box.clientHeight - PAD) / cell.height));
    if (cols === t.cols && rows === t.rows) return false;
    t.resize(cols, rows);
    this.stale = true;
    // The keyboard slides in over several frames; tell tmux once.
    clearTimeout(this.sizer);
    this.sizer = setTimeout(() => this.control({ t: "resize", cols: t.cols, rows: t.rows }), this.ws?.readyState === 1 ? 60 : 0);
    return true;
  }
  zoom(by) {
    const size = Math.min(24, Math.max(8, this.t.options.fontSize + by));
    this.t.options.fontSize = size;
    saved.set("termsize", size);
    this.fit();
  }

  /* --- typing --- */

  type(d) {
    cancelAnimationFrame(this.coast); // typing means you're back at the prompt
    if (this.keys?.mods && d.length === 1) d = this.keys.apply(d);
    this.send(d);
  }
  /* Ctrl-C copies when something is selected, like everywhere else. */
  shortcut(e) {
    if (e.type === "keydown" && (e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "c" && this.t.hasSelection()) {
      copyText(this.t.getSelection());
      this.t.clearSelection();
      e.preventDefault();
      return false;
    }
    // Ctrl-V and Ctrl-Shift-V: let the browser paste.
    return !(e.ctrlKey && e.key.toLowerCase() === "v");
  }

  /* --- scrollback ---
   * tmux keeps the history, and skips ahead when output comes in faster
   * than it can be shown, so what passed by here has holes. When you start
   * scrolling, the real thing is fetched and slipped in above the screen.
   * The answer also says whether a full-screen program is up, which gets
   * arrow keys instead. */

  async refreshHistory() {
    if (!this.stale || this.asking) return;
    this.stale = false;
    this.asking = true;
    this.control({ t: "history" });
    setTimeout(() => { this.asking = false; }, 1500);
  }
  history(alt, text) {
    this.asking = false;
    this.alt = alt;
    if (alt) return;
    const t = this.t, tmp = new Terminal({ cols: t.cols, rows: t.rows, scrollback: HISTORY, allowProposedApi: true });
    tmp.write(text, () => {
      const from = tmp._core._bufferService.buffer, to = t._core._bufferService.buffer;
      const lines = [], screen = [];
      if (text.length) for (let i = 0; i <= from.ybase + from.y; i++) lines.push(from.lines.get(i));
      for (let i = to.ybase; i < to.lines.length; i++) screen.push(to.lines.get(i));
      const above = to.ybase - to.ydisp;
      const kept = lines.slice(Math.max(0, lines.length - (to.lines.maxLength - screen.length)));
      to.lines.length = 0;
      for (const l of kept.concat(screen)) to.lines.push(l);
      to.ybase = kept.length;
      to.ydisp = Math.max(0, to.ybase - above);
      t._core.viewport?.syncScrollArea(true);
      t.refresh(0, t.rows - 1);
      tmp.dispose();
      this.synced?.();
    });
  }

  /* n > 0 goes back in time. */
  scroll(n, at) {
    if (this.t.modes.mouseTrackingMode !== "none") {
      // The program wants the wheel itself.
      const el = this.box.querySelector(".xterm-screen");
      for (let i = 0; i < Math.abs(n); i++)
        el.dispatchEvent(new WheelEvent("wheel", { deltaY: n > 0 ? -1 : 1, deltaMode: 1, clientX: at.x, clientY: at.y, bubbles: true, cancelable: true }));
    } else if (this.alt) {
      this.send(this.arrow(n > 0 ? "A" : "B").repeat(Math.abs(n)));
    } else {
      this.t.scrollLines(-n);
    }
  }
  wheel(e) {
    this.refreshHistory();
    if (this.t.modes.mouseTrackingMode !== "none" || !this.alt) return true;
    e.preventDefault();
    this.scroll(e.deltaY < 0 ? 3 : -3, { x: e.clientX, y: e.clientY });
    return false;
  }
  /* Finger scrolling, with momentum. */
  gestures() {
    let y = 0, x = 0, last = 0, speed = 0, rest = 0, moving = false;
    const cell = () => this.t._core._renderService.dimensions.css.cell.height || 16;
    const by = (px) => {
      rest += px / cell();
      const n = Math.trunc(rest);
      rest -= n;
      if (n) this.scroll(n, { x, y });
    };
    const opt = { capture: true, passive: false };
    this.box.addEventListener("touchstart", (e) => {
      cancelAnimationFrame(this.coast);
      if (e.touches.length !== 1) return;
      ({ clientY: y, clientX: x } = e.touches[0]);
      last = e.timeStamp; speed = rest = 0; moving = false;
      e.stopPropagation();
    }, opt);
    this.box.addEventListener("touchmove", (e) => {
      e.stopPropagation();
      if (e.touches.length !== 1) return;
      const now = e.touches[0].clientY, d = now - y;
      if (!moving && Math.abs(d) < 7) return;
      if (!moving) { moving = true; this.refreshHistory(); }
      e.preventDefault();
      speed = 0.7 * speed + 0.3 * (d / Math.max(1, e.timeStamp - last));
      last = e.timeStamp; y = now;
      by(d);
    }, opt);
    this.box.addEventListener("touchend", (e) => {
      if (!moving) return;
      e.preventDefault(); // no click: scrolling shouldn't open the keyboard
      e.stopPropagation();
      if (e.timeStamp - last > 60 || this.alt || this.t.modes.mouseTrackingMode !== "none") return;
      let v = speed, t0 = performance.now();
      const step = (t1) => {
        by(v * (t1 - t0));
        v *= Math.exp(-(t1 - t0) / 325);
        t0 = t1;
        if (Math.abs(v) > 0.02) this.coast = requestAnimationFrame(step);
      };
      this.coast = requestAnimationFrame(step);
    }, opt);
  }

  arrow(letter, mod = 0) {
    if (mod) return `\x1b[1;${mod + 1}${letter}`;
    return (this.t.modes.applicationCursorKeysMode ? "\x1bO" : "\x1b[") + letter;
  }

  /* --- text in and out --- */

  async text() {
    if (this.stale) await new Promise((ok) => { this.synced = ok; this.refreshHistory(); setTimeout(ok, 1500); });
    this.synced = null;
    const b = this.t.buffer.active, out = [];
    for (let i = 0; i < b.length; i++) {
      const l = b.getLine(i), s = l.translateToString(true);
      if (l.isWrapped && out.length) out[out.length - 1] += s; else out.push(s);
    }
    return out.join("\n").trimEnd();
  }
  async copySheet() {
    const text = await this.text();
    const pre = h("pre.output", { tabindex: "0" }, text || "Nothing here yet.");
    const l = sheet({ title: "Copy text", sub: "Select a part, or copy everything.", wide: true, body: pre,
      foot: h("button.primary", { onclick: () => { copyText(text); l.close(); } }, icon("copy"), "Copy all") });
    pre.scrollTop = pre.scrollHeight;
  }
  async paste() {
    try {
      if (!navigator.clipboard?.readText) throw 0;
      this.t.paste(await navigator.clipboard.readText());
    } catch {
      // Browsers only hand over the clipboard on secure pages; a text box
      // works everywhere.
      const area = h("textarea", { rows: 5, "aria-label": "Text to paste", placeholder: "Long-press here and choose Paste" });
      const l = sheet({ title: "Paste into terminal", body: area,
        foot: h("button.primary", { onclick: () => { this.t.paste(area.value); l.close(); } }, "Send") });
      area.focus();
    }
  }

  /* Also when coming back to the page. A window has one size, which tmux
   * gives to the device that used it last: looking at it counts as using it.
   * And if the connection died while the phone slept, this finds out. */
  show() {
    this.ready.then(() => {
      if (!this.t || this.closed || this.ended) return;
      const changed = this.fit();
      if (this.ws?.readyState > 1) this.connect();
      else if (!changed) this.control({ t: "resize", cols: this.t.cols, rows: this.t.rows });
    });
  }
  /* The network went away without either end being told. */
  redial() {
    const old = this.ws;
    if (!old || old.readyState > 1 || this.closed || this.ended) return;
    this.connect();
    old.close();
  }
  focus() { this.ready.then(() => this.t?.focus()); }
  close() {
    this.closed = true;
    Term.all.delete(this);
    clearTimeout(this.timer);
    this.watch?.disconnect();
    this.ws?.close();
    // A little later: xterm.js trips over its own timers if it goes at once.
    const t = this.t;
    if (t) setTimeout(() => t.dispose(), 50);
    this.box.remove();
    this.note.remove();
  }
}
const PAD = 6;
{
  const back = () => { if (!document.hidden) for (const t of Term.all) if (t.box.clientWidth) t.show(); };
  document.addEventListener("visibilitychange", back);
  addEventListener("focus", back);
  on("drop", () => Term.all.forEach((t) => t.redial()));
}

/* ---------- the keys phones don't have ----------
 * Two rows that fit any phone without scrolling. Ctrl and shift apply to
 * the next key; arrows repeat while held. */
class Keys {
  constructor(term) {
    this.term = term; // () => the Term to type into
    this.mods = 0; // 1 shift, 4 ctrl: the numbers terminals use
    const T = (label, fn, o = {}) => ({ label, fn, ...o });
    const raw = (s) => () => this.term().send(s);
    const cursor = (l) => () => { this.term().send(this.term().arrow(l, this.mods)); this.clear(); };
    const page = (n) => () => { this.term().send(this.mods ? `\x1b[${n};${this.mods + 1}~` : `\x1b[${n}~`); this.clear(); };
    const rows = [
      [T("esc", raw("\x1b")), T("^C", raw("\x03"), { cls: "danger", name: "Control C, stop" }), T("/", raw("/")), T("home", cursor("H")),
        T("▲", cursor("A"), { hold: true, name: "Up" }), T("end", cursor("F")), T("pg▲", page(5), { hold: true, name: "Page up" }), T("copy", () => this.term().copySheet())],
      [T("tab", () => { this.term().send(this.mods & 1 ? "\x1b[Z" : "\t"); this.clear(); }), T("ctrl", () => this.toggle(4), { mod: 4 }), T("shift", () => this.toggle(1), { mod: 1 }),
        T("◀", cursor("D"), { hold: true, name: "Left" }), T("▼", cursor("B"), { hold: true, name: "Down" }), T("▶", cursor("C"), { hold: true, name: "Right" }),
        T("pg▼", page(6), { hold: true, name: "Page down" }), T("paste", () => this.term().paste())],
    ];
    this.el = h("div.keys", { "aria-label": "Extra keys" }, rows.flat().map((k) => this.key(k)));
    // Tapping a key must not take the focus, or the keyboard would close.
    this.el.addEventListener("mousedown", (e) => e.preventDefault());
  }
  key({ label, fn, hold, mod, cls, name }) {
    let timer;
    const b = h("button" + (cls ? "." + cls : ""), { tabindex: "-1", "aria-label": name, "data-mod": mod }, label);
    const stop = () => clearTimeout(timer);
    b.addEventListener("pointerdown", (e) => {
      if (e.button) return;
      if (label === "copy" || label === "paste") return; // these open sheets: wait for the full tap
      b.classList.add("down");
      fn();
      if (hold) { const again = () => { fn(); timer = setTimeout(again, 45); }; timer = setTimeout(again, 380); }
    });
    for (const end of ["pointerup", "pointercancel", "pointerleave"]) b.addEventListener(end, () => { stop(); b.classList.remove("down"); });
    b.addEventListener("click", (e) => {
      if (label === "copy" || label === "paste" || e.detail === 0) fn(); // detail 0: activated without a pointer
    });
    return b;
  }
  toggle(m) {
    this.mods ^= m;
    this.paint();
    this.term().focus();
  }
  clear() { if (this.mods) { this.mods = 0; this.paint(); } }
  paint() {
    for (const b of this.el.querySelectorAll("[data-mod]")) {
      const on = !!(this.mods & +b.dataset.mod);
      b.classList.toggle("armed", on);
      b.setAttribute("aria-pressed", on);
    }
  }
  /* The armed modifiers, applied to one typed character. */
  apply(d) {
    const m = this.mods;
    this.clear();
    if (m & 4) {
      if (d === " ") return "\0";
      const c = d.toUpperCase().charCodeAt(0);
      if (c >= 63 && c <= 95) return String.fromCharCode(c === 63 ? 127 : c - 64);
    }
    return m & 1 ? d.toUpperCase() : d;
  }
}

/* What every terminal's menu offers. */
const termMenu = (t) => [
  ["copy", "Copy text", () => t.copySheet()],
  ["paste", "Paste", () => t.paste()],
  ["plus", "Bigger text", () => t.zoom(1)],
  ["minus", "Smaller text", () => t.zoom(-1)],
];

/* ---------- output of an app, and terminal apps ---------- */

function appTerminal(win, { focus, onexit }) {
  const keys = new Keys(() => term);
  const term = new Term(win.el, "app=" + encodeURIComponent(win.id), { focus, onexit });
  term.keys = keys;
  win.el.append(keys.el);
  return term;
}

Views.log = (win) => {
  const term = appTerminal(win, { onexit: () => Shell.back(win) });
  let installing = S.app(win.id).status === "installing";
  const off = on("apps", () => {
    const a = S.app(win.id);
    if (!a || (installing && a.status === "created")) return Shell.back(win);
    installing = a.status === "installing";
  });
  return {
    show: () => term.show(),
    close: () => { off(); term.close(); },
    menu: () => [...termMenu(term), null, ...appItems(S.app(win.id), { log: true })],
  };
};
Views.log.about = (id) => { const a = S.app(id); return a && { name: a.name + " output", color: a.color, icon: a.icon }; };

/* ---------- the Terminal app ---------- */

Views.terminal = (win) => {
  const tabs = h("div.tabs", { role: "tablist" }), body = h("div.panes");
  const terms = new Map(); // window id → Term
  let current = saved.get("tab"), listed = false, creating = false;
  const active = () => terms.get(current);
  const keys = new Keys(active);
  win.el.append(tabs, body, keys.el);

  async function add() {
    if (creating) return;
    creating = true;
    const r = await attempt(() => api("POST", "/api/windows"));
    creating = false;
    if (!r) return;
    if (!S.windows.some((w) => w.id === r.id)) S.windows = [...S.windows, { id: r.id, name: "shell", session: "phoned", command: "" }];
    choose(r.id);
  }
  function choose(id) {
    current = id;
    saved.set("tab", id);
    for (const [k, t] of terms) t.host.hidden = k !== id;
    if (id && !terms.has(id)) {
      const pane = h("div.pane");
      body.append(pane);
      const t = new Term(pane, "window=" + encodeURIComponent(id), { focus: Shell.active === win, onexit: () => gone(id) });
      t.keys = keys;
      terms.set(id, t);
    }
    active()?.show();
    if (Shell.active === win) active()?.focus();
    draw();
  }
  function gone(id) {
    terms.get(id)?.close();
    terms.get(id)?.host.remove();
    terms.delete(id);
    const i = S.windows.findIndex((w) => w.id === id);
    S.windows = S.windows.filter((w) => w.id !== id);
    if (id !== current) return draw();
    const next = S.windows[Math.min(i, S.windows.length - 1)];
    if (next) return choose(next.id);
    // Leaving the last shell closes the app, like anywhere else.
    current = null;
    saved.set("tab", null);
    Shell.close(win);
  }
  async function closeTab(w) {
    const busy = w.command && !/^-?(ba|z|fi|da|a|k|c|tc)?sh$/.test(w.command);
    if (busy && !(await ask({ title: `Close this tab?`, text: `${w.command} is still running in it and will be ended.`, yes: "Close tab", danger: true }))) return;
    if (await attempt(() => api("DELETE", "/api/windows/" + encodeURIComponent(w.id)))) gone(w.id);
  }
  const name = (w) => (w.session !== "phoned" ? w.session + ": " : "") + (w.name || w.command || "shell");
  function draw() {
    tabs.replaceChildren(
      ...S.windows.map((w) => h("div.tab" + (w.id === current ? ".on" : ""),
        h("button", { role: "tab", "aria-selected": String(w.id === current), onclick: () => choose(w.id) }, name(w)),
        w.id === current && h("button.x", { "aria-label": "Close tab " + name(w), onclick: () => closeTab(w) }, icon("close")))),
      h("button.add", { "aria-label": "New tab", title: "New tab", onclick: add }, icon("plus")));
    tabs.querySelector(".on")?.scrollIntoView({ block: "nearest", inline: "nearest" });
  }
  const off = on("windows", () => {
    if (Shell.active !== win) return;
    if (!listed) {
      listed = true;
      if (!S.windows.length) return add();
      choose(S.windows.some((w) => w.id === current) ? current : S.windows[0].id);
    }
    draw();
  });
  draw();
  return {
    show() { listed = false; Live.want("terminal", { windows: true }); },
    hide() { Live.want("terminal"); },
    close() { off(); Live.want("terminal"); for (const t of terms.values()) t.close(); },
    menu() {
      const w = S.windows.find((x) => x.id === current);
      return [
        ["plus", "New tab", add], null,
        ...(active() ? termMenu(active()) : []), null,
        ...(w ? [["grid", "Make this an app…", () => editApp(null, { window: w })]] : []),
      ];
    },
  };
};
