/* main.js — signing in and starting up. */
"use strict";

/* Shown until we have a token the server accepts. */
function lock() {
  if ($("#lock")) return;
  token = "";
  saved.set("token", null);
  const input = h("input", { type: "password", placeholder: "Token", "aria-label": "Token", autocomplete: "current-password", required: true });
  const el = h("div", { id: "lock" }, h("form", { onsubmit: (e) => { e.preventDefault(); enter(input.value); } },
    h("div.logo", "phone", h("i", "d")),
    h("p", "Open the link that ", h("code", "phoned serve"), " printed on your server, scan its code, or paste the token."),
    h("div.join", input, h("button.primary", "Unlock"))));
  $("#os").append(el);
  if (!COARSE) input.focus();
}
function enter(t) {
  token = (t.match(/[0-9a-f]{16,}/i) || [t.trim()])[0]; // a whole link works too
  api("GET", "/api/settings").then(() => {
    saved.set("token", token);
    $("#lock")?.remove();
    Live.start();
  }, (e) => toast(e.message, true));
}

{
  const link = location.hash.match(/[#&]t=([^&]+)/);
  if (link) {
    token = decodeURIComponent(link[1]);
    saved.set("token", token);
    history.replaceState(null, "", location.pathname + "#/"); // don't leave it in the address bar
  } else {
    token = saved.get("token") || "";
    if (!location.hash) history.replaceState(null, "", location.pathname + "#/");
  }

  // Paint what we knew last time right away; the live state replaces it.
  try {
    const old = JSON.parse(saved.get("state"));
    if (token && old) { S.apps = old.apps || []; S.settings = old.settings || {}; S.host = old.host || {}; S.loaded = true; }
  } catch { /* nothing usable saved */ }

  Fit.start();
  Home.start();
  Home.feed(true);
  if (token) Live.start(); else lock();
  // Back to where this address points, as soon as we know the apps.
  if (S.loaded) Shell.route();
  else { const off = on("apps", () => { off(); Shell.route(); }); }
}
