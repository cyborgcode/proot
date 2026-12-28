/* main.js — signing in and starting up. */
"use strict";

/* Shown until we have a token the server accepts. */
function lock() {
  if ($("#lock")) return;
  token = "";
  saved.set("token", null);
  const input = h("input", { type: "password", placeholder: "Link or token", "aria-label": "Link or token", autocomplete: "current-password", required: true });
  const paste = async () => {
    try { input.value = (await navigator.clipboard.readText()).trim(); } catch { /* not allowed, so they paste it themselves */ }
    input.value ? enter(input.value) : input.focus();
  };
  const el = h("div", { id: "lock" }, h("form", { onsubmit: (e) => { e.preventDefault(); enter(input.value); } },
    h("img", { src: $('link[rel="icon"]').href, alt: "", width: 84, height: 84 }),
    h("h1", "Sign in to phoned"),
    h("p", "Paste your sign-in link or your token."),
    h("div.join", input, navigator.clipboard?.readText && h("button", { type: "button", onclick: paste }, "Paste")),
    h("button.primary", "Sign in"),
    h("div.where", h("b", "Where to find it"),
      h("p", "On a device that's signed in, like the browser you came from: ", h("b", "Settings → Copy link"), "."),
      h("p", "Or on the server itself: ", h("code", "cat ~/.phoned/token")))));
  $("#os").append(el);
  if (!COARSE) input.focus();
}
function enter(t) {
  token = (t.match(/#t=([^&\s]+)/) || t.match(/([0-9a-f]{16,})/i) || [0, t.trim()])[1]; // a whole link works too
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
  App.start();
  if (token) Live.start(); else lock();
  // Back to where this address points, as soon as we know the apps.
  if (S.loaded) Shell.route();
  else { const off = on("apps", () => { off(); Shell.route(); }); }
}
