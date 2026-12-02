# Known issues

Open problems, verified against the current tree — last verified at `6749f33`, so an entry older than the code
around it is worth re-checking before it is trusted. Each entry says what breaks, why, and what the fix is, so
nobody has to rediscover it. Only a defect belongs here: a fix, and the reason it was chosen, live in
[`decisions.md`](decisions.md), and an entry leaves this file the moment it stops being one.

---

## 1. Interpolating a silent clip fails inside VHS

**Symptom** `video-rife` fails with `VHS failed to extract audio` when the clip has no audio track.

**Cause** `VHS_VideoCombine.audio` is `["1", 2]`, the audio output of `VHS_LoadVideo`
(`workflows/video-rife.json`). A silent source leaves nothing there to combine. Both H3 graphs wire audio the
same way and always produce it, so this only bites an imported or trimmed clip.

**Fix to decide** Detach the audio input when the source has no audio stream, at the cost of never carrying
audio through the interpolation. The media plan is declared in `registry.json` (`video-rife`), so this is an
`accepts`/binding question rather than a code branch.

---

## 2. A tool confirmation would hang the canvas's turn

**Symptom** None today — the frame cannot arrive. If AlayaCore is ever started with `--tool-confirm`, it asks the
adapter to allow a tool call (`SM tool_confirm`) and waits for `:tool_confirm <id>` or `:tool_decline <id>`.
`internal/agent` neither relays the question nor sends either answer, so the turn would wait until it is
cancelled, with nothing on screen saying why.

**Cause** `SpawnOptions.args` passes no `--tool-confirm`, and AlayaCore has no config-file key for one — it is a
command-line flag only (AlayaCore's own `internal/config/config.go`, not this tree's file of the same name; the
command line this server builds is `SpawnOptions.args()` in `internal/agent/spawn.go`) — so the confirmation set
is empty and the frame is never emitted. The canvas has no surface for the question either: it is the one thing
the agent can ask that needs a word back and is not a `tool` call the page can run.

**Fix to decide** Either answer it — a dialog in the panel, a message up the socket, and the
`:tool_confirm`/`:tool_decline` command down, the shape MCP's own confirmation already has — or refuse to start
when the flag is configured, so the gap is named at startup instead of found as a turn that never ends. The
second is the smaller change and the honest one while no surface exists to answer with.

---

## 4. A main-model override can be read but never written

**Symptom** Nothing shows the "using your choice" tag in the resource centre, and a workflow never renders a model
its graph does not name. The picker's words exist in both languages (`resourceMainModelFailed`, the
`mainModel*` labels) and the payload field is declared (`mainModel` in `services/api/resources.ts`), so the
feature looks present and is not.

**Cause** `MainModels` (`internal/store/preferences.go`) has two write methods and neither has a caller outside its
own tests: no route reaches them, and no client sends one. The reads are live — the resource status asks
(`FileForPack`, `FileForWorkflow`), `setup` applies whatever they answer, and `New`/`Load` run at startup — so
today the file is always empty and both reads answer "". The only way to set an override now is to hand-write
`data/main-models.json`.

**Fix to decide** Either finish it — a `PUT /api/resources/main-model` taking `{pack}` or `{workflow}` and `file`,
which is what the two methods already speak, plus the control in the resource centre — or delete the store and the
read paths that ask it, so the resource centre stops describing a choice nobody can make. Keeping it half-wired
costs a store, an index, two lookups, a payload shape that can never be populated, and a tag in the resource
centre that is read from it (`overridden`, set from a workflow's selected model — which is always none).

This is not a new finding: [decisions #107](decisions.md) removed the route and named this cost in its own
**Cost** section, and #37 removed the picker that route served. It stays here because the cost is still being
paid, and the file someone reads looking for problems is where a still-open question belongs.
