/* The public demo: a pretend server that lives in the browser. Loaded only
 * by the GitHub Pages build (scripts/build-demo.sh), before everything else;
 * phoned itself never serves it. It answers the same API the real server
 * does, so the interface in front of it is exactly the real one. */
"use strict";
(() => {
const now = () => new Date().toISOString(), ago = (min) => new Date(Date.now() - min * 60000).toISOString();
const sleep = (ms) => new Promise((ok) => setTimeout(ok, ms));
localStorage.setItem("phoned_token", "demo");
localStorage.removeItem("phoned_state");

/* ---------- the pretend phone ---------- */

let store = [];
const ready = fetch("store.json").then((r) => r.json()).then((s) => { store = s; for (const id of ["files", "memos", "claude", "htop"]) apps.push(fromStore(id, "created")); });
const pick = (list) => list[Math.floor(Math.random() * list.length)];
const lines = {
  "telegram-bot": () => `update #${1200 + Math.floor(Date.now() / 2000) % 9000} handled in ${20 + Math.floor(Math.random() * 60)}ms`,
  "home-page": () => `127.0.0.1 - "GET ${pick(["/", "/style.css", "/photos", "/about"])} HTTP/1.1" 200`,
};
const apps = [
  { id: "telegram-bot", name: "Telegram bot", kind: "service", icon: "🤖", color: "#1689b5", cmd: "python3 bot.py", cwd: "~/bot", autorestart: "on-crash", status: "running", has_window: true, started_at: ago(3300), cpu: 1.4, mem: 46e6 },
  { id: "home-page", name: "Home page", kind: "web", web: "3000", icon: "globe", color: "#d9692c", cmd: "npm start", cwd: "~/site", autorestart: "on-crash", status: "running", has_window: true, started_at: ago(800), cpu: 0.3, mem: 88e6 },
  { id: "price-watch", name: "Price watch", kind: "service", icon: "🛒", color: "#7a4fd0", cmd: "node watch.js", cwd: "~/watch", autorestart: "off", schedule: "0 3 * * *", zone: Intl.DateTimeFormat().resolvedOptions().timeZone, status: "exited", exit_code: 0, has_window: true, started_at: ago(500), ended_at: ago(498) },
  { id: "webhook", name: "Webhook", kind: "service", color: "#a8322d", cmd: "./server --port 4000", cwd: "~/hooks", autorestart: "on-crash", status: "crashloop", exit_code: 1, restarts: 4, has_window: true, has_crash_log: true, started_at: ago(41), ended_at: ago(41) },
  { id: "discord-relay", name: "Discord relay", kind: "service", color: "#5a6b86", cmd: "python3 relay.py", autorestart: "always", status: "killed", started_at: ago(700) },
];
const fromStore = (id, status) => {
  const e = store.find((x) => x.id === id);
  return { id, name: e.name, kind: e.kind, icon: e.icon, color: e.color, cmd: e.cmd, web: e.web, autorestart: e.autorestart || "off", catalog: id, status };
};
const crash = "$ ./server --port 4000\nlistening on :4000\nPOST /hook 200 12ms\nPOST /hook 200 9ms\ndb: dial tcp 127.0.0.1:5432: connect: connection refused\npanic: no database\n\ngoroutine 1 [running]:\nmain.main()\n\t/root/hooks/main.go:44 +0x1c5";
let windows = [{ id: "@1", name: "bash", session: "phoned", command: "bash", path: "/root" }], nextWindow = 2;
let settings = { wallpaper: "dusk", home: apps.map((a) => a.id) };
const app = (id) => apps.find((a) => a.id === id);
function start(a) { Object.assign(a, { status: "running", has_window: true, started_at: now(), ended_at: undefined, exit_code: undefined, restarts: 0, cpu: a.cpu || 0.6, mem: a.mem || 3e7 + Math.random() * 6e7 }); }
function end(a, status, code) { Object.assign(a, { status, ended_at: now(), exit_code: code, has_window: a.kind !== "terminal" }); }
function place(id) { if (!settings.home.includes(id)) settings.home = [...settings.home, id]; }

/* ---------- events ---------- */

let busy = "";
const feeds = new Set();
const say = (f, m) => f.onmessage?.({ data: JSON.stringify(m) });
function nextRun() { const d = new Date(); d.setHours(3, 0, 0, 0); if (d < new Date()) d.setDate(d.getDate() + 1); return d.toISOString(); }
const state = () => ({ t: "state", settings, host: { name: settings.name || "old-phone", version: "demo", arch: "arm64", android: true },
  apps: apps.map((a) => ({ ...a, next_run: a.schedule ? nextRun() : undefined })) });
const sys = () => ({ cores: 8, mem_total: 7.6e9, mem_free: 3.1e9 - 1e8 * Math.random(), disk_total: 118e9, disk_free: 64e9, battery: 82, charging: true });
const changed = () => { for (const f of feeds) { say(f, state()); if (f.want.windows) say(f, { t: "windows", list: windows }); } };
setInterval(() => {
  for (const f of feeds) {
    if (f.want.stats) say(f, { t: "stats", sys: sys(), apps: Object.fromEntries(apps.filter((a) => a.status === "running").map((a) => [a.id, { cpu: +(a.cpu * (0.7 + Math.random() * 0.8)).toFixed(1), mem: a.mem, line: lines[a.id]?.() }])) });
    else if (f.want.sys) say(f, { t: "sys", sys: sys() });
  }
}, 2000);

/* ---------- API ---------- */

const demoPage = (a) => URL.createObjectURL(new Blob([`<!doctype html><meta name="viewport" content="width=device-width,initial-scale=1"><title>${a.name}</title>
<style>*{box-sizing:border-box;margin:0}body{font:16px/1.5 system-ui,sans-serif;background:#10141f;color:#e9ecf4;min-height:100vh}
header{background:#1a2030;padding:15px 18px;font-weight:650}li{list-style:none;padding:14px 18px;border-bottom:1px solid #232b3d;display:flex;gap:12px}li b{flex:1;font-weight:500}li span{color:#97a1b8}
main{display:grid;place-content:center;text-align:center;min-height:80vh;padding:24px;gap:8px}p{color:#97a1b8;max-width:36ch}</style>${a.id === "files"
    ? `<header>Home</header><ul style="padding:0">${["📁 Memos", "📁 Music", "📁 Photos", "📁 bot", "📁 site"].map((n) => `<li><b>${n}</b><span>folder</span></li>`).join("")}<li><b>📄 readme.txt</b><span>2 KB</span></li><li><b>📄 backup.sh</b><span>1 KB</span></li></ul>`
    : `<main><h1></h1><p>On your own server, the real app opens here. This demo has no server behind it.</p></main><script>document.querySelector("h1").textContent=document.title</script>`}`], { type: "text/html" }));

async function answer(method, path, body) {
  await ready;
  await sleep(60);
  const [, , what, id, verb] = path.split("?")[0].split("/").map(decodeURIComponent), a = what === "apps" && app(id);
  switch (method + " " + what + (verb ? "/" + verb : "")) {
    case "GET settings": return settings;
    case "PATCH settings":
      settings = { ...settings, ...body };
      if (body.ntfy_topic && !/^https?:/.test(body.ntfy_topic)) settings.ntfy_topic = "https://ntfy.sh/" + body.ntfy_topic;
      changed();
      return settings;
    case "GET store": return { apps: store };
    case "POST store/install": {
      let x = apps.find((y) => y.catalog === id);
      if (!x) apps.push(x = fromStore(id));
      Object.assign(x, { status: "installing", has_window: true, started_at: now(), ended_at: undefined });
      place(id);
      changed();
      setTimeout(() => { if (x.status !== "installing") return; Object.assign(x, { status: "created", has_window: false }); changed(); }, 4500);
      return { id };
    }
    case "GET apps": return a || fail(404, "no such app");
    case "PATCH apps": Object.assign(a, body); changed(); return a;
    case "DELETE apps": apps.splice(apps.indexOf(a), 1); changed(); return {};
    case "GET apps/crash": return crash;
    case "POST apps": case "POST windows/adopt": {
      const nid = body.name.toLowerCase().replace(/[^a-z0-9_-]+/g, "-").replace(/^-+|-+$/g, "") || "app-" + Date.now() % 1000;
      if (app(nid)) return fail(409, `there already is an app called "${body.name}"`);
      const x = { ...body, id: nid };
      if (verb && body.takeover) windows = windows.filter((w) => w.id !== id);
      apps.push(x);
      start(x);
      place(nid);
      changed();
      return x;
    }
    case "POST apps/open": if (a.status !== "running") start(a); changed(); await sleep(500); return a.kind === "web" ? { ready: true, url: demoPage(a) } : {};
    case "POST apps/action":
      if (body.action === "stop") end(a, "stopped"); else start(a);
      changed();
      return {};
    case "GET update": case "POST update/check": case "POST update": case "POST restart":
      if (method === "POST" && what === "restart") { busy = "restarting"; setTimeout(() => { busy = ""; }, 1500); }
      return { version: "demo", latest: "demo", newer: false, percent: 0, busy };
    case "POST restart-killed": apps.filter((x) => x.status === "killed").forEach(start); changed(); return {};
    case "POST windows": { const w = { id: "@" + nextWindow++, name: "bash", session: "phoned", command: "bash", path: "/root" }; windows = [...windows, w]; changed(); return { id: w.id }; }
    case "GET windows": return windows.find((w) => w.id === id) || fail(404, "no such window");
    case "DELETE windows": windows = windows.filter((w) => w.id !== id); changed(); return {};
  }
  return fail(404, "not part of the demo");
}
function fail(status, error) { throw Object.assign(new Error(error), { status }); }

const realFetch = window.fetch.bind(window);
window.fetch = async (url, o = {}) => {
  if (!String(url).startsWith("/api/")) return realFetch(url, o);
  const json = (v, status = 200) => new Response(typeof v === "string" ? v : JSON.stringify(v), { status, headers: { "Content-Type": typeof v === "string" ? "text/plain" : "application/json" } });
  try { return json(await answer(o.method || "GET", String(url), o.body ? JSON.parse(o.body) : {})); } catch (e) { return json({ error: e.message }, e.status || 500); }
};

/* ---------- a pretend shell ---------- */

const enc = new TextEncoder(), dec = new TextDecoder();
const files = { "readme.txt": "This is the demo of phoned. Nothing here is real, but it works like the real thing.", "backup.sh": "#!/bin/sh\ntar czf /mnt/backup.tgz ~/Memos ~/Photos" };
const commands = {
  help: () => "This shell is pretend. Try: ls, cat readme.txt, echo, date, uptime, ps, seq 200, colors, clear, exit",
  ls: () => "\x1b[1;34mMemos  Music  Photos  bot  site\x1b[0m  backup.sh  readme.txt",
  cat: (f) => files[f] || `cat: ${f || ""}: No such file or directory`,
  echo: (...a) => a.join(" ").replace(/^(['"])(.*)\1$/, "$2"),
  date: () => new Date().toString(), pwd: () => "/root", whoami: () => "root", uname: () => "Linux old-phone aarch64 GNU/Linux",
  uptime: () => "up 12 days, 4:31, load average: 0.31, 0.28, 0.24",
  ps: () => ["  PID COMMAND", ...apps.filter((a) => a.status === "running").map((a, i) => String(4120 + i * 37).padStart(5) + " " + a.cmd)].join("\n"),
  seq: (n) => Array.from({ length: Math.min(+n || 10, 5000) }, (_, i) => i + 1).join("\n"),
  colors: () => [31, 33, 32, 36, 34, 35].map((c) => `\x1b[${c}m██ color ${c}\x1b[0m`).join("  "),
  htop: () => "On a real server this opens the process viewer. Here, look at the Tasks app.",
};
class Shell0 {
  constructor(out, exit) { Object.assign(this, { out, exit, line: "", past: [], at: 0 }); out("\x1b[2mA pretend shell: nothing here is real. Type help.\x1b[0m\r\n"); this.prompt(); }
  prompt() { this.out("\x1b[32mroot@old-phone\x1b[0m:\x1b[34m~\x1b[0m# "); }
  replace(s) { this.out("\b \b".repeat(this.line.length) + s); this.line = s; }
  take(s) {
    const go = s.match(/^\x1b(?:\[|O)([AB])$/);
    if (go) { this.at = Math.min(this.past.length, Math.max(0, this.at + (go[1] === "A" ? -1 : 1))); return this.replace(this.past[this.at] || ""); }
    if (s[0] === "\x1b" && !s.startsWith("\x1b[200~")) return;
    for (const c of s.replace(/\x1b\[20[01]~/g, "")) {
      if (c === "\r" || c === "\n") { this.out("\r\n"); this.run(this.line.trim()); this.line = ""; }
      else if (c === "\x7f" || c === "\b") { if (this.line) { this.line = this.line.slice(0, -1); this.out("\b \b"); } }
      else if (c === "\x03") { this.out("^C\r\n"); this.line = ""; this.prompt(); }
      else if (c === "\x04" && !this.line) this.exit();
      else if (c === "\x0c") { this.out("\x1b[2J\x1b[H"); this.prompt(); this.out(this.line); }
      else if (c >= " ") { this.line += c; this.out(c); }
    }
  }
  run(line) {
    if (line) { this.past.push(line); this.at = this.past.length; }
    const [cmd, ...args] = line.split(/\s+/);
    if (cmd === "exit") return this.exit();
    if (cmd === "clear") this.out("\x1b[2J\x1b[3J\x1b[H");
    else if (cmd) this.out((Object.hasOwn(commands, cmd) ? commands[cmd](...args) : `${cmd}: not found. This demo knows only a few commands; type help.`).replace(/\n/g, "\r\n") + "\r\n");
    this.prompt();
  }
}

/* ---------- sockets ---------- */

const RealSocket = window.WebSocket;
class DemoSocket {
  constructor(url) {
    const u = new URL(url);
    if (!u.pathname.startsWith("/api/")) return new RealSocket(url);
    this.readyState = 0;
    this.want = {};
    ready.then(() => sleep(40)).then(() => {
      if (this.readyState) return;
      this.readyState = 1;
      this.onopen?.();
      if (u.pathname.endsWith("/events")) { feeds.add(this); say(this, state()); } else this.terminal(u.searchParams);
    });
  }
  terminal(q) {
    const out = (s) => { const b = enc.encode(s), f = new Uint8Array(b.length + 1); f.set(b, 1); this.onmessage?.({ data: f.buffer }); };
    const quit = () => { say(this, { t: "exit" }); this.close(); };
    const a = app(q.get("app"));
    if (!a) {
      const id = q.get("window");
      this.shell = new Shell0(out, () => { windows = windows.filter((w) => w.id !== id); quit(); changed(); });
    } else if (a.status === "installing") {
      const steps = [`Getting ${a.name}`, "######################## 100.0%", "Unpacking", "Setting it up", `${a.name} is ready.`];
      steps.forEach((s, i) => (this.timers ||= []).push(setTimeout(() => out((i % 2 ? "" : "\x1b[1;36m") + s + "\x1b[0m\r\n"), 200 + i * 800)));
    } else if (a.kind === "terminal") {
      this.shell = new Shell0(out, () => { end(a, "exited", 0); quit(); changed(); });
    } else {
      out(`\x1b[2m$ ${a.cmd}\x1b[0m\r\n`);
      if (a.status === "running") this.timers = [setInterval(() => a.status === "running" && out((lines[a.id]?.() || "working…") + "\r\n"), 1400)];
      else out((a.status === "crashloop" ? crash.split("\n").slice(1).join("\r\n") + "\r\n\r\n\x1b[7m[phoned]\x1b[0m crash loop: giving up" : "wrote 4812 rows to prices.db\r\n\r\n\x1b[7m[phoned]\x1b[0m " + a.status) + "\r\n");
    }
  }
  send(d) {
    if (typeof d !== "string") return this.shell?.take(dec.decode(d));
    const m = JSON.parse(d);
    if (m.t === "ping") setTimeout(() => say(this, { t: "pong", n: m.n }), 24);
    if (m.t === "want") { this.want = m; if (m.sys || m.stats) say(this, { t: "sys", sys: sys() }); if (m.windows) say(this, { t: "windows", list: windows }); }
  }
  close() { if (this.readyState > 1) return; this.readyState = 3; feeds.delete(this); (this.timers || []).forEach(clearInterval); this.onclose?.({}); }
}
window.WebSocket = DemoSocket;

/* ---------- say what this is ---------- */

const css = document.createElement("style");
css.textContent = "#os{top:32px;height:calc(var(--vh) - 32px)}#demo{position:fixed;inset:0 0 auto;height:32px;z-index:99;background:#e9ecf4;color:#151a29;font-size:13.5px;display:flex;gap:6px;align-items:center;justify-content:center;white-space:nowrap}#demo a{color:#1d4fc4;font-weight:600}.typing #demo{display:none}.typing #os{top:0;height:var(--vh)}";
const bar = document.createElement("div");
bar.id = "demo";
bar.innerHTML = 'Demo with a pretend server. <a href="https://github.com/cyborgcode/proot">Get phoned</a>';
document.head.append(css);
document.body.append(bar);
})();
