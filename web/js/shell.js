/* shell.js — windows: opening, switching, recents, the navigation bar, the
 * address bar, and fitting everything above the phone's keyboard. */
"use strict";

/* Things that can be opened. A view builds its content once into win.el and
 * may define show(), hide(), close(), menu() and touch(). */
const Views = {};

const Shell = {
  wins: [], // most recently used first
  active: null,
  MAX: 6, // open windows keep running and use memory; the oldest goes

  /* key: "terminal", "store", "app/<id>", "log/<id>", … */
  open(key, { from, push = true } = {}) {
    closeLayers();
    this.overview(false);
    if (this.active?.key === key) return this.active;
    let w = this.wins.find((x) => x.key === key);
    if (!w) {
      const [kind, id] = key.split("/");
      const make = Views[kind];
      const about = make && (make.about ? make.about(id) : SYSTEM[kind]);
      if (!about) { this.home({ push: false }); return null; }
      w = { key, id, make, about, el: h("div.win.win-" + kind, { role: "region", "aria-label": about.name }) };
      w.slot = h("div.slot", { hidden: true }, w.el);
      $("#stage").append(w.slot);
      w.view = make(w) || {};
      this.wins.push(w);
    }
    if (this.active && !w.opener) w.opener = this.active.key;
    this.leave();
    this.wins = [w, ...this.wins.filter((x) => x !== w)];
    while (this.wins.length > this.MAX) this.close(this.wins.at(-1));
    this.active = w;
    document.documentElement.classList.add("in-app");
    $("#stage").hidden = $("#nav").hidden = w.slot.hidden = false;
    tint();
    this.bar();
    this.grow(w, from);
    w.view.show?.();
    if (push) this.address("#/" + key);
    return w;
  },

  leave() {
    const w = this.active;
    if (!w) return;
    if (w.el.contains(document.activeElement)) document.activeElement.blur();
    w.view.hide?.();
    w.slot.hidden = true;
    this.active = null;
  },

  home({ push = true } = {}) {
    closeLayers();
    this.overview(false);
    this.leave();
    document.documentElement.classList.remove("in-app");
    $("#stage").hidden = $("#nav").hidden = true;
    document.title = "phoned";
    emit("home");
    if (push && location.hash !== "#/") {
      // Step back to the home entry we came from, so the browser's back
      // button doesn't walk through every app opened today. Apps in frames
      // add entries of their own, hence going to it by name.
      const nav = window.navigation, home = nav?.entries().findLast((e) => e.index < nav.currentEntry.index && /#\/$/.test(e.url));
      if (home) nav.traverseTo(home.key); else this.address("#/");
    }
  },

  /* Close a window and return to the one it was opened from. */
  back(w) {
    const to = w === this.active && this.wins.some((x) => x.key === w.opener) && w.opener;
    if (to) { this.open(to, { push: false }); this.address("#/" + to, true); }
    this.close(w);
  },
  close(w) {
    if (w === this.active) this.home();
    w.view.close?.();
    w.slot.remove();
    this.wins = this.wins.filter((x) => x !== w);
    this.bar();
  },

  /* Apps can be edited while their window is open. */
  edited() {
    for (const w of [...this.wins]) {
      const was = w.about, now = w.make.about?.(w.id);
      if (!now) continue; // built in, or removed: then its view closes it
      w.about = now;
      const other = (...keys) => keys.some((k) => (was[k] || "") !== (now[k] || ""));
      if (other("kind", "web", "path")) {
        // It opens with something else now. The view starts the app, so
        // leave that to the next tap if it isn't running.
        if (w !== this.active || !isUp(now)) { this.close(w); continue; }
        w.view.close?.();
        w.el.replaceChildren();
        w.view = w.make(w) || {};
        w.view.show?.();
      }
      if (other("name", "icon", "color")) this.bar();
    }
  },

  /* Zoom out of the icon that was tapped. */
  grow(w, from) {
    if (!from || matchMedia("(prefers-reduced-motion: reduce)").matches) return;
    const r = from.getBoundingClientRect(), s = w.slot.getBoundingClientRect();
    if (!r.width || !s.width) return;
    w.slot.animate([
      { transform: `translate(${r.left - s.left}px,${r.top - s.top}px) scale(${r.width / s.width},${r.height / s.height})`, opacity: 0.4, borderRadius: "25%" },
      { transform: "none", opacity: 1, borderRadius: "0" },
    ], { duration: 220, easing: "cubic-bezier(.2,.8,.2,1)" });
  },

  /* --- navigation bar --- */

  bar() {
    const w = this.active;
    if (!w) return;
    document.title = w.about.name + " · phoned";
    // With room to spare, the bar doubles as a taskbar.
    const others = [...this.wins].sort((a, b) => a.key < b.key ? -1 : 1).map((x) =>
      h("button.task" + (x === w ? ".on" : ""), { title: x.about.name, "aria-label": x.about.name, onclick: () => this.open(x.key) }, tile(x.about)));
    $("#nav").replaceChildren(
      h("button.key", { "aria-label": "Home screen", title: "Home screen", onclick: () => this.home() }, icon("home")),
      h("div.tasks", others),
      h("button.title", { "aria-label": w.about.name + ", more actions", onclick: (e) => this.menu(e.currentTarget) },
        tile(w.about), h("span", w.about.name), icon("more")),
      h("button.key", { "aria-label": "Open apps", title: "Open apps", onclick: () => this.overview(true) }, icon("recents")));
  },
  menu(at) {
    const w = this.active;
    menu(at, [...(w.view.menu?.() || []), null, ["close", "Close", () => this.close(w)]]);
  },

  /* --- recents ---
   * The real windows, live and scaled down: moving them elsewhere in the
   * page would make framed apps reload. */
  overview(show) {
    const stage = $("#stage");
    if (show === stage.classList.contains("overview")) return;
    if (!show) {
      stage.classList.remove("overview");
      for (const w of this.wins) {
        w.card?.remove();
        w.el.style.cssText = "";
        w.slot.style.cssText = "";
        w.slot.hidden = w !== this.active;
        w.slot.classList.remove("carded");
      }
      return;
    }
    const W = stage.clientWidth, H = stage.clientHeight, k = Math.min(0.68, 560 / W);
    document.activeElement?.blur();
    this.wins.forEach((w, i) => {
      w.slot.hidden = false;
      w.slot.classList.add("carded");
      w.slot.style.cssText = `order:${i};width:${W * k}px;height:${H * k + 40}px`;
      w.el.style.cssText = `width:${W}px;height:${H}px;transform:scale(${k})`;
      w.card = h("div.card",
        h("div.cap", tile(w.about), h("span", w.about.name),
          h("button.round", { "aria-label": "Close " + w.about.name, onclick: (e) => { e.stopPropagation(); this.dismiss(w); } }, icon("close"))),
        h("button.cover", { "aria-label": "Switch to " + w.about.name, onclick: () => this.open2(w) }));
      this.swipe(w);
      w.slot.append(w.card);
    });
    stage.classList.add("overview");
    stage.scrollLeft = 0;
  },
  open2(w) {
    if (w !== this.active) return this.open(w.key);
    this.overview(false);
  },
  dismiss(w) {
    const last = this.wins.length === 1, wasActive = w === this.active;
    w.slot.remove();
    w.view.close?.();
    this.wins = this.wins.filter((x) => x !== w);
    if (last) { this.active = null; return this.home(); }
    if (wasActive) { this.active = null; this.address("#/", true); }
    this.wins.forEach((x, i) => x.slot.style.order = i);
  },
  /* Flick a card up to close it. */
  swipe(w) {
    let y0 = null, dy = 0;
    const c = w.card;
    c.addEventListener("pointerdown", (e) => { y0 = e.clientY; dy = 0; });
    c.addEventListener("pointermove", (e) => {
      if (y0 == null) return;
      dy = Math.min(0, e.clientY - y0);
      if (dy < -8) { c.setPointerCapture(e.pointerId); w.slot.style.transform = `translateY(${dy}px)`; w.slot.style.opacity = 1 + dy / 400; }
    });
    const end = (e) => {
      if (y0 == null) return;
      y0 = null;
      if (dy < -110) return this.dismiss(w);
      w.slot.style.transform = w.slot.style.opacity = "";
      if (dy < -8) c.addEventListener("click", (x) => x.stopPropagation(), { capture: true, once: true });
    };
    c.addEventListener("pointerup", end);
    c.addEventListener("pointercancel", end);
  },

  /* --- address bar ---
   * Every window has an address, so reloading (phones do that to idle tabs)
   * and the back gesture land where you'd expect. */
  address(hash, replace) {
    if (location.hash === hash) return;
    history[replace ? "replaceState" : "pushState"](null, "", hash);
  },
  route() {
    const key = decodeURIComponent(location.hash.replace(/^#\/?/, ""));
    if (key) this.open(key, { push: false }); else this.home({ push: false });
  },
};

on("apps", () => Shell.edited());

function closeLayers() {
  while (layers.length) layers.at(-1).close();
}

addEventListener("popstate", () => {
  if (layers.length || $("#stage").classList.contains("overview")) {
    // Back closes what's on top first. Undo the step it took.
    layers.length ? layers.at(-1).close() : Shell.overview(false);
    const here = Shell.active ? "#/" + Shell.active.key : "#/";
    if (location.hash !== here) history.pushState(null, "", here);
    return;
  }
  Shell.route();
});

/* ---------- fitting the screen ----------
 * Phone keyboards cover the page instead of shrinking it. #os follows the
 * part that's actually visible, so whatever sits at its bottom edge (the
 * terminal's keys, a sheet's buttons) ends up right above the keyboard.
 * Everything lives inside #os and the page behind it is black, so nothing
 * can show through or be tapped below. */
const Fit = {
  tallest: {},
  now() {
    const vv = window.visualViewport;
    if (vv && Math.abs(vv.scale - 1) > 0.05) return; // zoomed in: leave it alone
    const root = document.documentElement;
    let hgt = vv ? vv.height : innerHeight;
    // Opened from an iPhone's home screen, the page covers all of the screen, but iOS
    // may leave out the status bar's height. That would show as a black bar below.
    if (navigator.standalone) {
      const whole = innerWidth > innerHeight ? Math.min(screen.width, screen.height) : Math.max(screen.width, screen.height);
      const bar = parseFloat(getComputedStyle(root).getPropertyValue("scroll-padding-top")) || 0;
      if (whole > hgt && whole - hgt <= bar + 1) hgt = whole;
    }
    root.style.setProperty("--vh", hgt + "px");
    root.style.setProperty("--vy", (vv ? vv.offsetTop : 0) + "px");
    const w = innerWidth, a = document.activeElement;
    this.tallest[w] = Math.max(this.tallest[w] || 0, hgt);
    const typing = a && (a.matches("input,textarea,select") || a.tagName === "IFRAME");
    root.classList.toggle("typing", !!typing && this.tallest[w] - hgt > 120);
    emit("resize");
  },
  start() {
    const go = () => this.now();
    addEventListener("resize", go);
    visualViewport?.addEventListener("resize", go);
    visualViewport?.addEventListener("scroll", go);
    document.addEventListener("focusout", () => setTimeout(go, 60));
    go();
  },
};
