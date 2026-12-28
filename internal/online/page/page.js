/* The page of the app Online: shows what the program behind it says (state),
 * and tells it what the owner wants (set). See ../page.go. */
"use strict";

/* h("a.button", { href }, "text", more...) makes an element. */
function h(what, ...rest) {
  const [tag, ...classes] = what.split("."), el = document.createElement(tag);
  el.className = classes.join(" ");
  if (rest[0]?.constructor === Object) for (const [k, v] of Object.entries(rest.shift())) k in el ? el[k] = v : el.setAttribute(k, v);
  el.append(...rest.flat().filter((x) => x || x === 0));
  return el;
}
const b = (text) => h("b", text);
const out = (href, text, cls = "") => h("a" + cls, { href, target: "_blank", rel: "noopener noreferrer" }, text);
const wait = (text) => h("p.wait", { role: "status" }, text);
const note = (text) => text && h("small", text);

const Oops = document.querySelector("#oops");
let state, drawn = "", since = Date.now(), open = {}, sure = "";

/* ---------- talking to the program ---------- */

async function ask(change) {
  const r = await fetch(change ? "set" : "state", change && { method: "POST", body: JSON.stringify(change) });
  if (!r.ok) throw new Error(r.status === 500 ? await r.text() : "Online isn't answering.");
  const next = await r.json();
  if (next.state !== state?.state) since = Date.now();
  state = next;
  oops("");
  draw();
}
async function set(change) {
  sure = "";
  try { await ask(change); } catch (e) { oops(e.message); draw(true); }
}
function oops(text) { Oops.textContent = text; Oops.hidden = !text; }

let timer;
async function poll() {
  clearTimeout(timer);
  if (document.hidden) return;
  try { await ask(); } catch { oops("Online isn't answering. Trying again."); }
  timer = setTimeout(poll, 2000);
}
document.addEventListener("visibilitychange", poll); // back from signing in elsewhere

/* ---------- pieces ---------- */

function copy(label, value) {
  const field = h("input", { readOnly: true, value, "aria-label": label, onfocus: () => field.select() });
  const button = h("button", { onclick: async () => {
    let done = true;
    try { await navigator.clipboard.writeText(value); } catch { // only pages with https may do that
      field.focus();
      field.setSelectionRange(0, value.length);
      done = document.execCommand("copy");
    }
    button.textContent = done ? "Copied" : "Selected";
    setTimeout(() => { button.textContent = "Copy"; }, 1800);
  }, "aria-label": "Copy: " + label }, "Copy");
  return h("div.copy", field, button);
}

/* Something that Tailscale wants the owner to allow, on its own site. */
function allow(c, why) {
  if (!c?.url) return [c?.text ? h("p", "Tailscale says: " + c.text) : wait("Asking Tailscale")];
  return [h("p", why), out(c.url, "Allow it", ".button.primary"), note("Come back here afterwards. This page goes on by itself.")];
}

/* A button that asks again, since this page may not open dialogs. */
function twice(id, label, warning, change) {
  if (sure !== id) return h("button", { id, onclick: () => { sure = id; draw(true); } }, label);
  return h("div.row", h("p", warning), h("button.danger", { id, onclick: () => set(change) }, label), h("button", { onclick: () => { sure = ""; draw(true); } }, "Cancel"));
}

function ago(t) {
  const min = Math.round((Date.now() - new Date(t)) / 60000);
  const say = (n, unit) => new Intl.RelativeTimeFormat("en", { numeric: "auto" }).format(-n, unit);
  return min < 1 ? "just now" : min < 60 ? say(min, "minute") : min < 36 * 60 ? say(Math.round(min / 60), "hour") : say(Math.round(min / 1440), "day");
}

/* ---------- the page ---------- */

const Pages = {
  starting: (s) => h("section", h("h1", "Starting"), wait("One moment"), Date.now() - since > 15000 && note(s.note && "Tailscale says: " + s.note)),

  signin: (s) => h("section", h("h1", "Reach this server from anywhere"),
    h("p", "Tailscale connects this server with your own devices, wherever they are, and nobody else gets in. It's free for personal use."),
    s.url ? out(s.url, "Sign in to Tailscale", ".button.primary") : [wait("Getting a link to sign in"), Date.now() - since > 15000 && note(s.note)],
    note("If you're new there, signing in makes an account. Come back here afterwards. This page goes on by itself.")),

  approve: (s) => h("section", h("h1", "Approve this server"),
    h("p", "Your Tailscale network checks new machines first. Look for “phoned” in its list of machines."),
    out(s.url, "Open the list", ".button.primary")),

  on: (s) => [home(s), claude(s), calls(s), account(s)],
};

function home({ home, account }) {
  const it = h("section", h("h1", "This server on your other devices"));
  if (home.link) it.append(
    h("ol",
      h("li", h("p", "On the other phone or computer, install ", out("https://tailscale.com/download", "Tailscale"), " and sign in as ", b(account), ".")),
      h("li", h("p", "Open this link there, or scan the code with its camera."), copy("Link to this server", home.link), h("img.qr", { src: home.qr, alt: "The same link as a QR code" }))),
    note("Only devices in your Tailscale network can open it. The link also signs in to phoned, so keep it to yourself."));
  else if (home.ask) it.append(...allow(home.ask, "Tailscale wants your OK once, so that this server gets a secure address of its own."));
  else it.append(wait("Getting a certificate for the address. This takes about a minute."), note(home.note) || "");
  return it;
}

const Trouble = {
  missing: "Beeper isn't installed. Get it from the store and sign in there.",
  signedout: "Beeper isn't signed in anymore. Reinstall it from the store to sign in again.",
  stopped: "Beeper isn't running. Start it from the home screen.",
};
const NoCalls = {
  missing: "Ringback isn't installed. Get it from the store, and try a call with it first.",
  signedout: "Ringback doesn't know which phone to call yet. Open it to sign in to Linphone.",
  nokey: "Ringback has no key for Gemini yet, which does the talking. Open it to enter one.",
  stopped: "Ringback isn't running. Start it from the home screen.",
};

/* Whether the address can be reached from the internet already. */
function reach(c) {
  return [c.ready ? h("p.fine", "Claude can reach this server.") : wait("Opening the address to the internet. The first time, this can take ten minutes."), !c.ready && note(c.note) || ""];
}
const lastHere = (t) => h("small", t ? "Claude was last here " + ago(t) + "." : "Claude hasn't been here yet.");

function claude({ claude: c }) {
  const it = h("section", h("h1", "Claude and your chats"));
  if (!c.claude) {
    it.append(h("p", "This connects Claude, and Claude Duet, to Beeper on this server. Claude can then read all your chats there."),
      h("p", "For that, one address opens to the internet. It leads only to Beeper, and only with a key."),
      c.beeper === "missing" ? h("p.warn", Trouble.missing) : h("button.primary", { id: "connect", onclick: () => set({ claude: true }) }, "Connect Claude"));
    return it;
  }
  const off = twice("off", "Disconnect Claude", "The address closes right away. The key stays the same for next time.", { claude: false });
  if (c.ask) {
    it.append(...allow(c.ask, "Tailscale wants your OK once, so that this one address can be reached from the internet."), off);
    return it;
  }
  if (Trouble[c.beeper]) it.append(h("p.warn", Trouble[c.beeper]));
  const show = c.ready || open.steps;
  it.append(...reach(c),
    show ? steps(c.url, c.key) : h("button", { id: "steps", onclick: () => { open.steps = true; draw(true); } }, "Show the next steps already"),
    h("label", h("span", b("Claude may send messages"), h("small", "Without this, Claude can only search and read. With it, Claude can also send, archive and set reminders in your name. Have it ask you first.")),
      h("input", { type: "checkbox", id: "send", checked: c.send, role: "switch", onchange: (e) => set({ send: e.target.checked }) })),
    lastHere(c.used),
    h("div.row", twice("key", "New key", "The old key stops working. In Claude you then have to remove the connector and add it again.", { newKey: true }), off));
  return it;
}

/* The same for calls, which have an address and a key of their own. */
function calls({ claude: c }) {
  const it = h("section", h("h1", "Calls from Claude"));
  if (!c.calls) {
    it.append(h("p", "Claude, and Claude Duet, can ring your phone. The app Ringback on this server makes the calls, and Gemini does the talking."),
      h("p", "For that, one address opens to the internet. It leads only to Ringback, and only with a key."),
      c.ringback === "missing" ? h("p.warn", NoCalls.missing) : h("button.primary", { id: "calls", onclick: () => set({ calls: true }) }, "Let Claude call me"));
    return it;
  }
  const off = twice("callsoff", "No more calls", "Claude can't call you anymore, right away. The key stays the same for next time.", { calls: false });
  if (c.ask) {
    it.append(...allow(c.ask, "Tailscale wants your OK once, so that this one address can be reached from the internet."), off);
    return it;
  }
  if (NoCalls[c.ringback]) it.append(h("p.warn", NoCalls[c.ringback]));
  it.append(...reach(c),
    c.ready || open.callsteps ? steps(c.callsUrl, c.callsKey) : h("button", { id: "callsteps", onclick: () => { open.callsteps = true; draw(true); } }, "Show the next steps already"),
    h("p", "Then ask Claude: ", b("Call me and tell me a joke."), " This is a connector of its own, next to the one for your chats."),
    lastHere(c.called),
    h("div.row", twice("callskey", "New key", "The old key stops working. In Claude you then have to remove the connector and add it again.", { newCallsKey: true }), off));
  return it;
}

function steps(url, key) {
  return h("ol",
    h("li", h("p", "Open ", out("https://claude.ai/customize/connectors", "Claude's connectors"), ", tap ", b("Add"), " and then ", b("Add custom connector"), ".")),
    h("li", h("p", "Paste this address and tap ", b("Continue"), "."), copy("Address for Claude", url)),
    h("li", h("p", "As ", b("Sign-in method"), " choose ", b("API key"), " and paste this key. ", b("Send as"), " has to say ", b("Authorization: Bearer"), "."), copy("Key for Claude", key),
      h("details", { open: !!open.other, ontoggle: (e) => { open.other = e.target.open; } }, h("summary", "There's no “API key” to choose?"),
        h("p", "Choose ", b("No sign-in"), ", open ", b("Request headers"), ", pick ", b("authorization"), " and paste this:"), copy("Header for Claude", "Bearer " + key))),
    h("li", h("p", "Tap ", b("Add"), ". It then works wherever you use Claude, in Duet too.")));
}

function account(s) {
  const day = s.expires && new Date(s.expires).toLocaleDateString("en", { day: "numeric", month: "long", year: "numeric" });
  return h("section", h("h1", "Tailscale"),
    h("p", "Signed in as ", b(s.account), ". This server is the machine ", b(s.name), " there."),
    day && h("p", "On ", b(day), " Tailscale wants you to sign in again, and until then nothing here works from outside. To avoid that, open ",
      out("https://login.tailscale.com/admin/machines", "your machines"), ", tap ⋯ next to ", b(s.name), " and choose ", b("Disable key expiry"), "."),
    twice("signout", "Sign out", "Your other devices and Claude lose this server until you sign in again here.", { signOut: true }));
}

function draw(force) {
  if (!state) return;
  const slow = Date.now() - since > 15000;
  const now = JSON.stringify([state, slow, state.claude.used && ago(state.claude.used), state.claude.called && ago(state.claude.called)]);
  if (now === drawn && !force) return;
  drawn = now;
  const focus = document.activeElement?.id;
  document.querySelector("main").replaceChildren(...[Pages[state.state](state)].flat());
  if (focus) document.getElementById(focus)?.focus();
}
poll();
