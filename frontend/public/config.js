// Runtime configuration, copied from public/ into dist/ at build time.
//
// When the server serves the canvas it answers `/config.js` itself, with the workspace preferences it
// holds (data/settings.json) — this file is then never read (docs/decisions.md #220). It is what a static
// host with no server in the request path serves instead: an empty document, which the canvas treats as
// "read the preferences over HTTP" and does not save over until it has.
//
// Assign window.__RUNTIME_CONFIG__ here when a value has to be baked into the bundle. The keys the frontend
// reads are LOCAL_SERVER_URL (the address, when the canvas is served from somewhere else),
// LOCAL_SERVER_HOST / LOCAL_SERVER_PORT (the older shape of the same thing) and SETTINGS — see
// src/constant/runtime-config.ts, and `firstPaintScript` in internal/server/runtime_config.go for the
// server's own copy of the same list.
window.__RUNTIME_CONFIG__ = window.__RUNTIME_CONFIG__ || {};
