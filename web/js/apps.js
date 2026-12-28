/* apps.js — what opens in windows: apps' own pages, and the Store, Tasks
 * and Settings apps. Also the form for adding and editing apps. */
"use strict";

/* ---------- an app's window ---------- */

Views.app = (win) => {
  const a = S.app(win.id);
  if (a.kind === "web") return webView(win);
  // Terminal programs: make sure it runs, then show its screen.
  let term, gone = false;
  attempt(() => api("POST", `/api/apps/${win.id}/open`)).then((ok) => {
    if (gone) return;
    if (!ok) return Shell.close(win);
    term = appTerminal(win, { focus: a.kind === "terminal", onexit: () => Shell.close(win) });
    if (Shell.active === win) term.show();
  });
  return {
    show: () => term?.show(),
    close: () => { gone = true; term?.close(); },
    menu: () => [...(term ? termMenu(term) : []), null, ...appItems(S.app(win.id), { log: true })],
  };
};
Views.app.about = (id) => S.app(id);

/* A web app: started if needed, then shown in a frame of its own. */
function webView(win) {
  const cover = h("div.cover"), app = () => S.app(win.id);
  let frame, run = "", turn = 0;
  win.el.append(cover);

  function say(title, text, ...buttons) {
    const a = app() || win.about;
    cover.hidden = false;
    cover.replaceChildren(tile(a), h("h2", title), text && h("p", text), buttons.length && h("div.row", buttons));
  }
  const output = () => app()?.has_window && h("button.quiet", { onclick: () => Shell.open("log/" + win.id) }, icon("terminal"), "Show output");
  const again = (label) => h("button.primary", { onclick: load }, label);

  async function load() {
    const me = ++turn, a = app();
    if (!a) return;
    say(isUp(a) ? "Opening " + a.name : "Starting " + a.name);
    cover.classList.add("busy");
    let r, err;
    try { r = await api("POST", `/api/apps/${win.id}/open`); } catch (e) { err = e; }
    if (me !== turn) return;
    cover.classList.remove("busy");
    if (err) return say("It didn't start", err.message, again("Try again"), output());
    if (!r.ready) return say(isUp(app()) ? "Still starting" : a.name + " stopped",
      isUp(app()) ? "It's taking longer than usual. The first start often does." : "It ended before its page was ready. Its output usually says why.", again("Try again"), output());
    const base = webOrigin(r.port), url = r.url || webEntry(r, a);
    if (!r.url && !(await reachable(base))) {
      if (me !== turn) return;
      return say("This address is blocked", `${a.name} is running, but ${base} can't be reached from here. If you use a tunnel, a proxy or a firewall, let ports ${r.port} and up through as well.`, again("Try again"));
    }
    if (me !== turn) return;
    run = app()?.started_at;
    frame?.remove();
    frame = h("iframe", { title: a.name, src: url, allowfullscreen: true, allow: "clipboard-read; clipboard-write; fullscreen; autoplay; encrypted-media; picture-in-picture" });
    frame.addEventListener("load", () => { cover.hidden = true; });
    win.el.append(frame);
  }
  const off = on("apps", () => {
    const a = app();
    if (!a) return Shell.close(win);
    if (!run || a.started_at === run && isUp(a)) return;
    if (isUp(a)) { run = ""; return load(); } // it was restarted
    turn++;
    run = "";
    say(isDown(a) ? a.name + " crashed" : a.name + " isn't running", describe(a) + ".", again("Start"), output());
  });
  const a = app();
  if (a.status === "crashloop") say(a.name + " crashed", describe(a) + ".", again("Start again"), a.has_crash_log && h("button.quiet", { onclick: () => whyItFailed(app()) }, icon("alert"), "What happened?"));
  else load();
  return {
    close: () => { turn++; off(); },
    menu: () => [
      ["restart", "Reload page", load],
      ["open", "Open in new tab", newTab], null,
      ...appItems(app()),
    ],
  };
  async function newTab() {
    const tab = window.open("about:blank"); // now, while the tap still counts
    const r = await attempt(() => api("POST", `/api/apps/${win.id}/open`));
    if (!r?.ready || !tab) return tab?.close();
    tab.opener = null;
    tab.location = r.url || webEntry(r, app());
  }
}
/* Web apps have a port each, on the address that phoned was opened at. */
const webOrigin = (port) => `${location.protocol}//${location.hostname}:${port}`;
const webEntry = (r, a) => `${webOrigin(r.port)}/__phoned/enter?k=${r.ticket}&to=${encodeURIComponent(a.path || "/")}`;
async function reachable(base) {
  try { return (await fetch(base + "/__phoned/ping", { signal: AbortSignal.timeout(6000) })).ok; } catch { return false; }
}

/* ---------- page scaffolding ---------- */

function page(win, title, ...actions) {
  const body = h("div.content");
  win.el.append(h("div.scroll", h("header.top", h("h1", title), actions), body));
  return body;
}
const group = (title, ...rows) => h("section.group", title && h("h2", title), h("div.rows", rows));

/* ---------- Store ---------- */

const GUIDE = "https://github.com/cyborgcode/proot/blob/HEAD/docs/store-apps.md";
let storeAsk;
function store({ again } = {}) {
  if (again) storeAsk = null;
  return storeAsk ||= api("GET", "/api/store").then((r) => (S.store = r.apps), (e) => { storeAsk = null; throw e; });
}
const installed = (e) => S.apps.find((a) => a.catalog === e.id);

/* The button that moves an app through its life in the store. */
function getButton(e) {
  const a = installed(e);
  const b = (label, cls, fn) => h("button.get" + cls, { onclick: (ev) => { ev.stopPropagation(); fn(); }, "aria-label": `${label} ${e.name}` }, label);
  if (!a || a.status === "not-installed") return b("Get", "", () => install(e.id));
  if (a.status === "installing") return b("Installing", ".busy", () => Shell.open("log/" + a.id));
  if (a.status === "install-failed") return b("Retry", ".bad", () => install(e.id));
  if (a.update) return b("Update", ".primary", () => install(e.id));
  return b("Open", ".primary", () => launch(a));
}

Views.store = (win) => {
  let query = "", failed = "";
  const search = h("label.search", icon("search"), h("input", { type: "search", placeholder: "Search", "aria-label": "Search the store", oninput: (e) => { query = e.target.value.trim().toLowerCase(); draw(); } }));
  const body = page(win, "Store", search);
  function draw() {
    if (failed) return body.replaceChildren(h("p.blank", failed));
    if (!S.store) return body.replaceChildren(h("p.blank", "Loading"));
    const hit = S.store.filter((e) => !query || [e.name, e.tagline, e.about, e.category].join(" ").toLowerCase().includes(query));
    const cats = [...new Set(hit.filter((e) => !e.folder).map((e) => e.category))];
    const row = (e) => h("div.row.tap" + (e.problem ? ".bad" : ""), { onclick: () => detail(e) }, tile(e),
      h("button.words", { "aria-label": "About " + e.name }, h("b", e.name), h("small", e.problem || e.tagline || e.folder)), !e.problem && getButton(e));
    body.replaceChildren(
      ...(hit.length ? [] : [h("p.blank", `Nothing here matches “${query}”. You can still add any program yourself.`)]),
      ...cats.map((c) => group(c, hit.filter((e) => !e.folder && e.category === c).map(row))),
      group("Your own", hit.filter((e) => e.folder).map(row),
        h("div.row.tap", { onclick: () => editApp() }, tile({ name: "+", icon: "plus", color: "#39445c" }),
          h("button.words", h("b", "Add your own app"), h("small", "A bot, a script, a server: anything you can start with a command")), icon("next")),
        h("a.row.tap", { href: GUIDE, target: "_blank", rel: "noreferrer" }, tile({ name: "Store", icon: "store", color: "#39445c" }),
          h("span.words", h("b", "Make an app for the store"), h("small", "One that installs with a tap. The guide is on GitHub")), icon("open"))));
  }
  function detail(e) {
    const l = sheet({ title: e.name, sub: e.tagline, body: h("div.detail",
      e.problem && h("p.callout", icon("alert"), h("span", h("b", "It can't be installed yet. "), e.problem, ".")),
      e.experimental && h("p.callout", icon("alert"), h("span", h("b", "Experimental. "), e.experimental)),
      e.about && h("p", e.about),
      e.notes && h("ul", e.notes.map((n) => h("li", n))),
      h("dl", e.size && [h("dt", "Takes up"), h("dd", e.size)], !e.problem && [h("dt", "Version"), h("dd", e.version)],
        /^https?:/.test(e.homepage) && [h("dt", "Website"), h("dd", h("a", { href: e.homepage, target: "_blank", rel: "noreferrer" }, new URL(e.homepage).hostname))],
        e.folder && [h("dt", "Folder"), h("dd", e.folder)])),
      foot: !e.problem && getButton(e) });
    l.el.querySelector("footer .get")?.addEventListener("click", () => l.close());
  }
  const offs = [on("apps", draw)];
  draw();
  store({ again: true }).then(draw, (e) => { if (!S.store) failed = e.message; draw(); });
  return { show: draw, close: () => offs.forEach((f) => f()) };
};

/* ---------- Tasks ---------- */

Views.tasks = (win) => {
  const body = page(win, "Tasks");
  const meters = h("div.gauges"), up = h("div.rows"), down = h("div.rows"), wins = h("div.rows");
  const sections = [h("section.group", h("h2", "Running"), up), h("section.group", h("h2", "Not running"), down), h("section.group", h("h2", "Open terminals"), wins)];
  body.append(meters, ...sections);

  const row = () => {
    const el = h("div.row.tap", h("span"), h("button.words", h("b"), h("small")), h("span.nums", h("b"), h("small")), h("button.round", { "aria-label": "Actions" }, icon("more")));
    el.addEventListener("click", (e) => { const more = e.target.closest(".round"); more ? el.more(more) : el.go(); });
    return el;
  };
  function fill(el, t, name, sub, n1, n2) {
    const look = t.name + t.icon + t.color;
    if (el.look !== look) { el.look = look; el.children[0].replaceChildren(tile(t)); }
    const set = (n, v) => { if (n.textContent !== v) n.textContent = v; };
    set(el.children[1].children[0], name); set(el.children[1].children[1], sub);
    set(el.children[2].children[0], n1); set(el.children[2].children[1], n2);
  }
  function draw() {
    if (Shell.active !== win) return;
    const sys = S.sys, cpu = Object.values(S.stats).reduce((n, s) => n + s.cpu, 0);
    const g = (label, value, part, text) => h("div.gauge", h("small", label), h("b", value), h("i", { style: { "--p": Math.min(100, Math.round(part * 100)) + "%" } }), h("small", text));
    meters.replaceChildren(...(sys ? [
      g("Memory", bytes(sys.mem_free) + " free", 1 - sys.mem_free / (sys.mem_total || 1), "of " + bytes(sys.mem_total)),
      g("Storage", bytes(sys.disk_free) + " free", 1 - sys.disk_free / (sys.disk_total || 1), "of " + bytes(sys.disk_total)),
      g("Processor", Math.round(cpu / (sys.cores || 1)) + "%", cpu / 100 / (sys.cores || 1), "used by your apps"),
      sys.battery != null && g("Battery", sys.battery + "%", sys.battery / 100, sys.charging ? "charging" : "not charging"),
    ].filter(Boolean) : []));
    const running = S.apps.filter((a) => isUp(a) || a.status === "installing").sort((a, b) => (S.stats[b.id]?.mem || 0) - (S.stats[a.id]?.mem || 0));
    const rest = S.apps.filter((a) => !running.includes(a));
    const show = (el, a) => {
      const s = S.stats[a.id];
      el.go = () => launch(S.app(a.id)); el.more = (b) => appMenu(b, S.app(a.id));
      fill(el, a, a.name, (isUp(a) && s?.line) || describe(a) + (a.next_run && !isUp(a) ? `. Next: ${clock(a.next_run)}` : ""), isUp(a) && s ? s.cpu + "%" : "", isUp(a) && s?.mem ? bytes(s.mem) : "");
      el.classList.toggle("bad", isDown(a));
    };
    keyed(up, running, (a) => a.id, row, show);
    keyed(down, rest, (a) => a.id, row, show);
    keyed(wins, S.windows, (w) => w.id, row, (el, w) => {
      el.go = () => { saved.set("tab", w.id); Shell.wins.filter((x) => x.key === "terminal").forEach((x) => Shell.close(x)); Shell.open("terminal"); };
      el.more = (b) => menu(b, [
        ["open", "Open", el.go],
        ["grid", "Make this an app…", () => editApp(null, { window: w })], null,
        ["trash", "Close it", async () => { if (await ask({ title: "Close this terminal?", text: `${w.command || "Whatever is running"} in it will be ended.`, yes: "Close it", danger: true })) attempt(() => api("DELETE", "/api/windows/" + encodeURIComponent(w.id))); }, { danger: true }],
      ]);
      fill(el, { name: w.name, icon: "terminal", color: SYSTEM.terminal.color }, w.name || "shell", `${w.command || "shell"} in ${w.path || "~"}`, "", w.session === "phoned" ? "" : w.session);
    });
    [running, rest, S.windows].forEach((l, i) => { sections[i].hidden = !l.length && i > 0; });
    if (!running.length) { up.known = null; up.replaceChildren(h("p.blank", "Nothing is running. Tap an app on your home screen to start it.")); }
    else up.querySelector(".blank")?.remove();
  }
  const offs = ["apps", "stats", "windows"].map((x) => on(x, draw));
  return {
    show() { Live.want("tasks", { stats: true, windows: true }); draw(); },
    hide() { Live.want("tasks"); },
    close() { Live.want("tasks"); offs.forEach((f) => f()); },
  };
};

/* ---------- Settings ---------- */

Views.settings = (win) => {
  const body = page(win, "Settings");
  const patch = (p, done) => attempt(() => api("PATCH", "/api/settings", p)).then((r) => { if (r) { S.settings = r; if (done) toast(done); } return r; });
  const row = (name, text, ...control) => h("div.row", h("div.words", h("b", name), text && h("small", text)), control);

  const papers = h("div.papers", { role: "radiogroup", "aria-label": "Wallpaper" }, Object.entries(WALLPAPERS).map(([id, name]) =>
    h("button", { role: "radio", "data-paper": id, "aria-label": name, title: name, onclick: () => { document.documentElement.dataset.wallpaper = id; mark(id); patch({ wallpaper: id }); } })));
  const mark = (id) => papers.querySelectorAll("button").forEach((b) => b.setAttribute("aria-checked", String(b.dataset.paper === id)));

  const name = h("input", { placeholder: S.host.name || "", value: S.settings.name || "", maxlength: 40, autocomplete: "off", "aria-label": "Name of this server" });
  const naming = h("form.stack", { onsubmit: (e) => { e.preventDefault(); patch({ name: name.value }, "Saved").then((r) => { if (r) name.value = r.name || ""; }); } },
    h("div.join", name, h("button.primary", "Save")));

  const topic = h("input", { placeholder: "my-phone-alerts", autocomplete: "off", spellcheck: "false", "aria-label": "ntfy topic", value: S.settings.ntfy_topic || "" });
  const alerts = h("form.stack", { onsubmit: (e) => { e.preventDefault(); patch({ ntfy_topic: topic.value }, "Saved").then((r) => { if (r) topic.value = r.ntfy_topic || ""; }); } },
    h("p", "Get a push message when an app crashes or Android closes it. Install the ", h("a", { href: "https://ntfy.sh", target: "_blank", rel: "noreferrer" }, "ntfy app"), ", subscribe to a topic only you know, and enter it here."),
    h("div.join", topic, h("button.primary", "Save")));

  /* Which apps start by themselves. The list is only made anew when it differs, so that a switch keeps its focus. */
  const boot = h("div.boot");
  const drawBoot = () => {
    const apps = S.apps.filter((a) => !["not-installed", "installing", "install-failed"].includes(a.status)), look = JSON.stringify(apps.map((a) => [a.id, a.name, a.icon, a.color]));
    if (boot.look !== look) {
      boot.look = look;
      boot.replaceChildren(...(apps.length ? apps.map((a) => {
        const box = h("input.switch", { type: "checkbox", role: "switch", "data-id": a.id, "aria-label": `Start ${a.name} on boot` });
        box.addEventListener("change", async () => { box.disabled = true; if (!(await attempt(() => api("PATCH", "/api/apps/" + a.id, { boot: box.checked })))) box.checked = !box.checked; box.disabled = false; });
        return h("label.row.tap", tile(a), h("div.words", h("b", a.name)), box);
      }) : [h("p.blank", "Your apps will be listed here.")]));
    }
    for (const box of boot.querySelectorAll("input")) if (!box.disabled) box.checked = !!S.app(box.dataset.id)?.boot;
  };
  const size = h("output", fontSize());
  const step = (by) => () => {
    const n = Math.min(24, Math.max(8, +size.textContent + by));
    size.textContent = n;
    saved.set("termsize", n);
    for (const w of Shell.wins.filter((x) => /^(terminal|log|app)/.test(x.key))) if (w.el.querySelector(".term")) Shell.close(w);
  };

  /* Updating and restarting phoned. The server does it all; this only asks how far it is. */
  const news = h("small", { role: "status" }), newsButton = h("button"), again = h("button", { onclick: () => restart() }, icon("restart"), "Restart");
  let soft = {}, asking = false, closed = false;
  const drawSoft = () => {
    const { busy, latest, newer, percent, error } = soft, v = S.host.version || "?";
    news.textContent = busy === "downloading" ? `Getting version ${latest}: ${percent}%` : busy ? "Restarting"
      : asking ? `Version ${v}. Looking for a newer one.` : error ? sentence(error)
      : newer ? `Version ${latest} is here. You have ${v}. Your apps get their updates with it.` : latest ? `Version ${v} is the newest.` : `Version ${v}`;
    newsButton.textContent = newer ? (error ? "Try again" : "Update") : "Check";
    newsButton.className = newer ? "primary" : "";
    newsButton.onclick = newer ? update : () => check(true);
    newsButton.disabled = !!busy || asking || !S.live;
    again.disabled = !!busy || !S.live;
  };
  const check = async (again) => {
    if (asking || soft.busy) return;
    asking = true; drawSoft();
    try { soft = await api("POST", "/api/update/check", { again }); } catch (e) { soft = { ...soft, error: e.message }; }
    asking = false; drawSoft();
    if (soft.busy) follow(); // started on another device
  };
  /* Until phoned is back, or it says why not. */
  const follow = async () => {
    for (const end = Date.now() + 15 * 60000; !closed && Date.now() < end;) {
      await new Promise((ok) => setTimeout(ok, 500));
      try { const now = await api("GET", "/api/update"); if (!now.busy) { soft = now; break; } soft = now; } catch { soft = { ...soft, busy: "restarting" }; }
      drawSoft();
    }
    if (closed) return;
    if (soft.error) saved.set("updating", null);
    drawSoft();
    if (!soft.error && !saved.get("updating")) toast("phoned is running again");
    if (!soft.latest) check();
  };
  const update = async () => {
    saved.set("updating", soft.latest);
    if (!(await attempt(() => api("POST", "/api/update")))) return saved.set("updating", null);
    soft = { ...soft, busy: "downloading", percent: 0, error: "" }; drawSoft(); follow();
  };
  const restart = async () => {
    if (!(await attempt(() => api("POST", "/api/restart")))) return;
    soft = { ...soft, busy: "restarting", error: "" }; drawSoft(); follow();
  };

  const link = h("small");
  const app = App.installed ? row("App on this device", "Installed. It updates itself together with your server.")
    : row("App on this device", "Its own icon, the whole screen, and it opens at once.", h("button", { onclick: () => App.install() }, "Install"));
  const full = document.fullscreenEnabled && h("button", { onclick: () => (document.fullscreenElement ? document.exitFullscreen() : document.documentElement.requestFullscreen()) }, icon("full"), "Toggle");
  body.append(
    group("Name", naming),
    group("Wallpaper", papers),
    group("Start on boot",
      h("p.hint", `These apps start by themselves when phoned starts after ${S.host.android ? "the phone" : "the machine"} restarts. `,
        S.host.android && ["phoned itself needs Termux:Boot for that. ", h("a", { href: "https://github.com/cyborgcode/proot#start-on-boot", target: "_blank", rel: "noreferrer" }, "How to set it up")]),
      boot),
    group("Alerts", alerts),
    group("Display",
      row("Terminal text size", null, h("div.stepper", h("button", { "aria-label": "Smaller", onclick: step(-1) }, icon("minus")), size, h("button", { "aria-label": "Bigger", onclick: step(1) }, icon("plus")))),
      full && !App.installed && row("Full screen", "Hides the browser's own bars.", full)),
    group("Software",
      app,
      h("div.row.software", h("div.words", h("b", "phoned"), news), newsButton),
      row("Restart phoned", "Takes a few seconds. Your apps keep running.", again)),
    group("Connection",
      h("div.row", h("div.words", h("b", "Your server"), link)),
      h("div.row", h("div.words", h("b", "About phoned"), h("small", "What it can do, and how it works")), h("a.button", { href: "https://github.com/cyborgcode/proot", target: "_blank", rel: "noreferrer" }, "Project page")),
      row("Sign in on another device", "Copies a link to open or paste there. It contains your token, so whoever has it controls this server.",
        h("button", { onclick: () => copyText(signInLink()) }, "Copy link")),
      row("Sign out", "Forgets the token on this device only.", h("button.danger", { onclick: async () => {
        if (await ask({ title: "Sign out of this device?", text: "You'll need the link or token from your server to get back in. Your apps keep running.", yes: "Sign out", danger: true })) { saved.set("token", null); saved.set("state", null); location.hash = ""; location.reload(); }
      } }, icon("signout"), "Sign out"))));
  const draw = () => {
    mark(document.documentElement.dataset.wallpaper);
    drawBoot();
    link.textContent = S.live ? `${S.host.name || "Connected"}, at ${location.host}` + (S.rtt != null ? `. Answers in ${S.rtt} ms.` : ".") : "Reconnecting";
    drawSoft();
  };
  const offs = [on("live", draw), on("apps", draw)];
  draw();
  return { show() { draw(); check(); }, close() { closed = true; offs.forEach((f) => f()); } };
};

/* ---------- adding and editing apps ---------- */

const KINDS = [["web", "Web page", "It serves a page on a port"], ["terminal", "Terminal", "You use it in a terminal"], ["service", "Background", "It just runs, like a bot"]];

async function editApp(a, { window: w } = {}) {
  if (w) { // as it is now: someone may have just changed to another folder
    w = await attempt(() => api("GET", "/api/windows/" + encodeURIComponent(w.id)));
    if (!w) return;
  }
  let full = { kind: "service", autorestart: w ? "off" : "on-crash", cwd: w?.path || "", cmd: w?.start_command || "", name: w?.start_command ? w.name : "" };
  if (a) {
    full = await attempt(() => api("GET", "/api/apps/" + a.id));
    if (!full) return;
    full.kind = a.kind;
  }
  const f = (name, props = {}) => h(props.rows ? "textarea" : "input", { name, autocomplete: "off", autocapitalize: "off", spellcheck: "false", value: full[name] ?? "", ...props });
  const field = (label, input, hint) => h("label.field", h("span", label), input, hint && h("small", hint));
  let color = full.color || "", kind = full.kind;

  const preview = h("span"), name = f("name", { required: true, placeholder: "My bot", maxlength: 80 });
  const glyph = f("icon", { placeholder: "Emoji", maxlength: 16, "aria-label": "Icon: an emoji or a letter" });
  const swatches = h("div.swatches", { role: "radiogroup", "aria-label": "Color" }, PALETTE.map((c) => h("button", { type: "button", role: "radio", "aria-label": c, style: { "--c": c }, onclick: () => { color = c; look(); } })));
  function look() {
    preview.replaceChildren(tile({ name: name.value || "?", icon: glyph.value.trim(), color: color || colorFor(name.value) }));
    swatches.querySelectorAll("button").forEach((b, i) => b.setAttribute("aria-checked", String(PALETTE[i] === color)));
  }
  name.oninput = glyph.oninput = look;

  const port = f("web", { placeholder: "3000", required: false });
  const web = h("div", field("Port of its page", port, "phoned also passes it to your program as $PORT. An address or unix:/path works too."));
  const kinds = h("div.segments", { role: "radiogroup", "aria-label": "What it is" }, KINDS.map(([k, label, text]) =>
    h("button", { type: "button", role: "radio", onclick: () => { kind = k; pick(); } }, h("b", label), h("small", text))));
  function pick() {
    kinds.querySelectorAll("button").forEach((b, i) => b.setAttribute("aria-checked", String(KINDS[i][0] === kind)));
    web.hidden = kind !== "web";
    port.required = kind === "web";
  }
  const restart = h("select", { name: "autorestart" }, [["off", "Leave it stopped"], ["on-crash", "Start it again if it crashed"], ["always", "Always start it again"]].map(([v, t]) => h("option", { value: v, selected: v === full.autorestart }, t)));
  const env = h("textarea", { rows: 3, autocapitalize: "off", spellcheck: "false", placeholder: "API_KEY=abc123", value: Object.entries(full.env || {}).map(([k, v]) => k + "=" + v).join("\n") });
  const takeover = w && h("label.check", h("input", { type: "checkbox", checked: true }), "Close the terminal it runs in now, and start it again as an app");
  const errors = h("p.error", { role: "alert", hidden: true });

  // A schedule means the time where it was written, not where the server is.
  const here = Intl.DateTimeFormat().resolvedOptions().timeZone || "", zone = h("span");
  const schedule = f("schedule", { placeholder: "0 3 * * *" }), moved = () => schedule.value.trim() !== (full.schedule || "");
  schedule.oninput = () => { zone.textContent = (moved() || !full.schedule ? here : full.zone) || "server"; };
  schedule.oninput();

  const form = h("form.form", { id: "appform", onsubmit: save },
    h("div.looks", preview, h("div", field("Name", name), h("div.pair", field("Icon", glyph), h("div.field", h("span", "Color"), swatches)))),
    field("Command", f("cmd", { rows: 2, required: true, placeholder: "python3 bot.py" })),
    field("Folder", f("cwd", { placeholder: "Home folder" })),
    h("div.field", h("span", "What it is"), kinds), web,
    field("When it ends", restart),
    h("details", { open: !!(full.schedule || full.env || full.path) }, h("summary", "More"),
      field("Schedule", schedule, ["Cron format, in ", zone, " time. 0 3 * * * starts it every day at 3:00."]),
      field("Variables", env, "One NAME=value per line."),
      field("Start page", f("path", { placeholder: "/" }), "For web pages that don't start at /.")),
    takeover, errors);
  const l = sheet({ title: a ? "Edit " + a.name : w ? "Make this an app" : "Add your own app", body: form,
    foot: h("button.primary", { type: "submit", form: "appform" }, a ? "Save" : "Add and start") });
  look();
  pick();
  if (!COARSE) name.focus();

  async function save(e) {
    e.preventDefault();
    const d = Object.fromEntries(new FormData(form));
    const vars = {};
    for (const line of env.value.split("\n").map((x) => x.trim()).filter(Boolean)) {
      const i = line.indexOf("=");
      vars[i < 0 ? line : line.slice(0, i).trim()] = i < 0 ? "" : line.slice(i + 1);
    }
    const body = { ...d, kind, color, env: vars, web: kind === "web" ? d.web : a?.web && kind === a.kind ? a.web : "" };
    if (moved()) body.zone = here;
    if (w) body.takeover = takeover.querySelector("input").checked;
    try {
      const r = a ? await api("PATCH", "/api/apps/" + a.id, body)
        : await api("POST", w ? `/api/windows/${encodeURIComponent(w.id)}/adopt` : "/api/apps", body);
      l.close();
      toast(a ? "Saved" + (isUp(a) ? ". Restart it to apply changes." : "") : r.name + " is on your home screen");
      if (!a) Shell.home();
    } catch (err) {
      errors.textContent = err.message;
      errors.hidden = false;
      errors.scrollIntoView({ block: "nearest" });
    }
  }
}
