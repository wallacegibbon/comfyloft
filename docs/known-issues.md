# Known issues

Open problems, verified against the current tree — last verified at `c655524`, so an entry older than the code
around it is worth re-checking before it is trusted. Each entry says what breaks, why, and what the fix is, so
nobody has to rediscover it. Only a defect belongs here: a fix, and the reason it was chosen, live in
[`decisions.md`](decisions.md), and an entry leaves this file the moment it stops being one — leaving its number
behind. The gap it leaves is not untidiness to be closed: comments and tests cite these entries by position
(`docs/known-issues.md #5` in `frontend/src/lib/canvas/save-queue.ts`), so renumbering the rest would move the
ground under every sentence that cites one, which is what one pass over this file once did to four sentences in
the record. If the numbers ever do move again, every citation of them moves in the same commit —
`npm run check:decisions` asks each such number of this file, and fails until it is true again
([#375](decisions.md)).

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
adapter to allow a tool call (`SM tool-confirm-request`) and waits for `:tool-confirm <call-id>` or
`:tool-decline <call-id>`. `internal/agent` neither relays the question nor sends either answer, so the turn
would wait until it is cancelled, with nothing on screen saying why.

**Cause** `SpawnOptions.args` passes no `--tool-confirm`, and AlayaCore has no config-file key for one — it is a
command-line flag only (AlayaCore's own `internal/config/config.go`, not this tree's file of the same name; the
command line this server builds is `SpawnOptions.args()` in `internal/agent/spawn.go`) — so the confirmation set
is empty and the frame is never emitted. The canvas has no surface for the question either: it is the one thing
the agent can ask that needs a word back and is not a `tool` call the page can run.

The other question the agent can ask that needs a word back is MCP's, and AlayaCore's wire v20 moved its name
out of the way of this one: the confirm command became the authorize command, because it confirms nothing — it
carries the OAuth code the browser produced — while the tool command really does confirm a tool call. So
"confirm" is one concept in the vocabulary, and it is the one this entry is about. Nothing here sent either
name: `internal/agent` writes `cancel` and `model-load` itself and forwards whatever command the page names, so
the renames cost this tree no code. It is recorded because the fix below copies that trio, and a client still
sending the old name is answered `request-unknown-command` — every name a client invents is hyphenated since
v22, and the codes are lower case with it (#376).

**Fix to decide** Either answer it — a dialog in the panel, a message up the socket, and the
`:tool-confirm`/`:tool-decline` commands down, the shape the MCP authorization commands already have
(`:mcp-authorize`/`:mcp-decline`) — or refuse to start when the flag is configured, so the gap is named at
startup instead of found as a turn that never ends. The second is the smaller change and the honest one while no
surface exists to answer with.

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

---

## 5. The last edit before a page closes can go unwritten

**Symptom** Edit a canvas, and close the tab in the moment between a save starting and it answering, having edited
again in that window: the newest state is not on disk. Nothing says so — the canvas looked saved, and the flush
that exists for exactly this moment ran.

**Cause** The save queue runs one save per canvas at a time, and that ordering is what makes `If-Match` mean
anything: a second request would carry the version the first one has just invalidated. So when `pagehide` asks
for everything pending, a canvas whose request is already in flight has nothing left it is allowed to send, and
`flush` returns without one — asserted, not assumed, by "a change made during a save has no safe request to ride
on when the page goes away" in `frontend/tests/canvas-save-queue.test.ts`. The much
likelier case, a debounce that had not fired yet, *is* covered: that flush goes out with `keepalive`
([decisions #177](decisions.md)), and the whole question is recorded in the queue's own header.

**Fix to decide** Send the newest document at `pagehide` with no `If-Match`, accepting that a second tab or the
agent then loses their work without anyone being asked — which is the trade the conflict dialog was built to
refuse; or cancel the in-flight request and re-send, which asks the same question and adds a request that may
already have been applied. Doing neither is a choice, not an oversight: the window is one request to a server on
this machine wide, and every wider case is already written.

---

## 6. The angle knob promises a camera position the workflow does not deliver

**Symptom** A multi-angle card records the angle that was asked for — `back-left view (rotated 81 degrees left)` —
and the picture that comes back is not that view. Measured on one canvas (`canvases/6b98fc0cfde7`, one source image,
six runs): 279° asked for a view from behind-left and came back a front three-quarter view of the same cat; −26°
asked for a low-angle shot and came back at or above eye level; only 54° landed, as the top-down view it asked for.
The sides of the horizontal axis are the part people check first, and #377 is why they are not the complaint: the
card and the graph never named opposite sides.

**Cause** The request carries the angle twice and neither copy is a camera instruction. The workflow's camera node
turns the numbers into eight direction phrases and three shot sizes (`<sks> left side view eye-level shot medium
shot`), and the card's sentence goes into the same prompt beside it; both are natural language the model weighs
rather than a projection it applies. What the node also computes — a camera position, `_build_camera_info`, the same
formula the canvas's orbit preview draws — is sent to the graph as `camera_info` and **nothing reads it**: no node in
`image-qwen21-angle` takes it. So the geometry the preview shows never reaches the model, and the words that do are
a bias. Nothing in this tree inverts a number on the way out (`horizontal` binds `params.horizontalAngle` with
`transform: "int"`), so this is not a sign to flip.

**Fix to decide** Either make the knob honest about what it is — label the three controls as a suggested viewpoint
rather than a position, and say so in the dialog's note — or change what the prompt carries so the trained phrase
line is the only angle instruction (the card's sentence beside it is what #377 rejected removing, because it also
carries "do not merely apply perspective distortion"; the two would have to be split, which the record then has to
keep straight). Both need runs to judge: the same source at a few angles, before and after, on the machine with the
LoRA. A third possibility is upstream — the node pack's preview and its phrase table describe the same camera
position with different vocabularies, and only the phrases reach the model — but that is another repository, and the
evidence above does not show its table to be wrong.

**What is not the cause** Not the card's wording (#377 fixed the one place it named the wrong level), and not the
preview's side either — that was mirrored and is now the side the picture comes from (#378), which is what makes
this entry about the *magnitude* and not about a reflection. The drag now moves the handle the way it is dragged, on both axes (#379), and the bearing the dial names is
mirrored into the graph by its own binding.
