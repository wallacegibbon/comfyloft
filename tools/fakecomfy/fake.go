package main

// The job store and the thing that makes a submitted graph look like it is rendering.
//
// A run in comfyloft is a poll: submit, then ask /history until it answers. So the fake's whole job
// is to make that question take time and then answer it — and, over /ws, to say something in the
// meantime, because the progress bar and the preview frames are the part of the product a person
// actually watches.
//
// /history is answered with `{}` until the render is over, which is what a real ComfyUI does with a
// prompt it has not finished. That is deliberate: answering early with a `running` status would
// exercise a branch the real server never takes, and the polling loop in `waitForHistory` is
// exactly the code that needs covering.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"
	"sync"
	"time"

	"comfyloft/internal/generate"
	"comfyloft/internal/workflow"
)

// jobState is where one simulated render has got to.
type jobState string

const (
	stateQueued      jobState = "queued"
	stateRunning     jobState = "running"
	stateDone        jobState = "done"
	stateFailed      jobState = "failed"
	stateInterrupted jobState = "interrupted"
)

// job is one submitted workflow.
type job struct {
	id       string
	number   int
	clientID string
	graph    workflow.Graph
	kind     mediaKind
	// plan is the step count read off the graph's samplers, using the same estimator the server
	// uses. Sharing it is what makes the fake's progress events line up with the plan the hub builds
	// from the same graph, so the bar the canvas draws is the bar a real run would draw.
	plan generate.StepPlan

	state       jobState
	outputs     map[string]any
	files       []*fakeFile
	failMessage string

	submittedAt time.Time
	finishedAt  time.Time
	// cancel stops the render goroutine, which is what an interrupt or a queue delete means here.
	cancel context.CancelFunc
}

// fakeFile is one artifact the fake has produced and can serve from /view.
type fakeFile struct {
	Filename  string
	Subfolder string
	Type      string
	Kind      mediaKind
	Body      []byte
	Mime      string
	NodeID    string
}

// fake is the whole stand-in.
type fake struct {
	opts      *options
	catalogue *catalogue
	// catalogueWarnings are the graphs the catalogue could not read, printed once at startup.
	catalogueWarnings []string
	root              string
	startedAt         time.Time

	mu    sync.Mutex
	jobs  map[string]*job
	order int
	// uploads holds what POST /upload/image stored, keyed the way /view addresses a file.
	uploads map[string]*fakeFile
	// sockets are the open /ws connections by the clientId they arrived with. A render pushes to the
	// socket that submitted it, which is how ComfyUI behaves and how the hub's BindPrompt expects
	// to find it.
	sockets map[string]*wsConn

	failSubmissions int
	failExecutions  int
	// failMessage is what an injected failure carries. It defaults to the command line's and can be
	// replaced per injection, so a test can say which failure it is staging.
	failMessage string

	// unknownClasses are class types submitted graphs referenced that the catalogue does not list.
	// They are reported rather than rejected: refusing would make the fake a second availability
	// check, and what it is for is being permissive about graphs and strict about nothing but the
	// protocol.
	unknownClasses map[string]bool
}

func newFake(opts *options, catalogue *catalogue, warnings []string, root string) *fake {
	return &fake{
		opts:              opts,
		catalogue:         catalogue,
		catalogueWarnings: warnings,
		root:              root,
		startedAt:         time.Now(),
		jobs:              map[string]*job{},
		uploads:           map[string]*fakeFile{},
		sockets:           map[string]*wsConn{},
		failSubmissions:   opts.FailSubmissions,
		failExecutions:    opts.FailExecutions,
		unknownClasses:    map[string]bool{},
	}
}

// submit records a submission and starts its render.
func (f *fake) submit(graph workflow.Graph, clientID string) *job {
	f.mu.Lock()
	f.order++
	current := &job{
		id:          fmt.Sprintf("fake-%d-%s", f.order, randomToken()),
		number:      f.order,
		clientID:    clientID,
		graph:       graph,
		kind:        f.opts.resolveKind(graph),
		plan:        generate.EstimateStepPlan(graph),
		state:       stateQueued,
		outputs:     map[string]any{},
		submittedAt: time.Now(),
	}
	f.noteUnknownClassesLocked(graph)
	f.jobs[current.id] = current
	f.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	current.cancel = cancel
	go f.render(ctx, current)
	return current
}

// render plays one job out: progress events and preview frames until the duration is up, then the
// record /history will answer with.
func (f *fake) render(ctx context.Context, current *job) {
	steps := current.plan.Total
	if steps <= 0 {
		// A graph with no sampler still has to finish, and a fixed handful of ticks keeps the bar
		// moving rather than jumping from nothing to done.
		steps = 4
	}
	tick := f.opts.Duration / time.Duration(steps+1)
	if tick < time.Millisecond {
		tick = time.Millisecond
	}

	f.setState(current, stateRunning)
	for step := 1; step <= steps; step++ {
		select {
		case <-ctx.Done():
			f.interrupt(current)
			return
		case <-time.After(tick):
		}
		f.pushProgress(current, step, steps)
		f.pushPreview(current, step, steps)
	}

	if f.takeExecutionFailure() {
		current.failMessage = f.currentFailMessage()
		f.setState(current, stateFailed)
		f.pushExecution(current, "execution_error")
		f.log("prompt %s failed on purpose: %s", current.id, current.failMessage)
		return
	}

	f.complete(current)
}

// currentFailMessage reports the message an injected failure carries.
func (f *fake) currentFailMessage() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failMessage == "" {
		return f.opts.FailMessage
	}
	return f.failMessage
}

// setFailMessage records the message the next injected failures carry.
func (f *fake) setFailMessage(message string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if message != "" {
		f.failMessage = message
	}
}

// takeExecutionFailure spends one of the injected execution failures, if any are left.
func (f *fake) takeExecutionFailure() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failExecutions <= 0 {
		return false
	}
	f.failExecutions--
	return true
}

// complete writes the outputs and finishes the job.
func (f *fake) complete(current *job) {
	prefix := filenamePrefix(current.graph)
	extension, mime := current.kind.fileExtension()
	nodeID := outputNodeID(current.graph)
	// Rendered before the lock is taken: encoding a frame is the slowest thing a job does, and doing
	// it under the mutex would stall the /history polls of every other run for its duration.
	body := current.kind.render(prefix, 1, 1, f.opts.overrideFor(current.kind))
	filename := fmt.Sprintf("%s_%05d%s", prefix, current.number, extension)

	f.mu.Lock()
	entry := map[string]any{"filename": filename, "subfolder": "", "type": "output"}
	// The output key differs per node family: VHS writes `gifs` even for an MP4, ComfyUI's own
	// savers write `images` or `audio`. `collectOutputFiles` reads all four, so the fake writes the
	// key the real node would have written rather than a convenient one.
	current.outputs[nodeID] = map[string]any{outputKeyFor(current.kind): []any{entry}}
	current.files = append(current.files, &fakeFile{
		Filename: filename,
		Type:     "output",
		Kind:     current.kind,
		Body:     body,
		Mime:     mime,
		NodeID:   nodeID,
	})
	current.state = stateDone
	current.finishedAt = time.Now()
	f.mu.Unlock()

	f.pushExecution(current, "execution_success")
	f.log("prompt %s finished: %s %s", current.id, current.kind, filename)
}

// interrupt stops a running job, which is what /interrupt and a queue delete mean here.
func (f *fake) interrupt(current *job) {
	f.mu.Lock()
	if current.state == stateDone || current.state == stateFailed {
		f.mu.Unlock()
		return
	}
	current.state = stateInterrupted
	current.finishedAt = time.Now()
	f.mu.Unlock()

	if current.cancel != nil {
		current.cancel()
	}
	f.pushExecution(current, "execution_interrupted")
	f.log("prompt %s interrupted", current.id)
}

func (f *fake) setState(current *job, state jobState) {
	f.mu.Lock()
	current.state = state
	f.mu.Unlock()
}

// pushProgress sends one progress_state event in the shape `handleMessage` decodes: per-node value
// and max, which the hub folds into one bar using the plan it built from the same graph.
func (f *fake) pushProgress(current *job, step, total int) {
	nodes := map[string]any{}
	if len(current.plan.Steps) == 0 {
		// No sampler to report against, so the event carries a synthetic node. The hub only records
		// nodes it has in its plan, so a real node id would be dropped and the bar would never move.
		nodes["__fake__"] = map[string]any{
			"node_id": "__fake__", "value": step, "max": total, "display_node_id": "__fake__",
		}
	} else {
		for nodeID, planned := range current.plan.Steps {
			nodes[nodeID] = map[string]any{
				"node_id": nodeID, "value": planned * step / total, "max": planned,
				"display_node_id": nodeID,
			}
		}
	}
	f.emit(current, "progress_state", map[string]any{"prompt_id": current.id, "nodes": nodes})
}

// pushPreview sends one kj_preview_override frame. The image travels as bare base64, which is what
// the server's preview route decodes.
func (f *fake) pushPreview(current *job, step, total int) {
	if !f.opts.Preview {
		return
	}
	body := current.kind.render(filenamePrefix(current.graph), step, total, f.opts.overrideFor(current.kind))
	if len(body) == 0 {
		return
	}
	_, mime := current.kind.fileExtension()
	f.emit(current, "kj_preview_override", map[string]any{
		"image":   base64.StdEncoding.EncodeToString(body),
		"mime":    mime,
		"step":    step,
		"total":   total,
		"node_id": outputNodeID(current.graph),
	})
}

func (f *fake) pushExecution(current *job, kind string) {
	f.emit(current, kind, map[string]any{"prompt_id": current.id})
}

// emit writes one event to the socket that submitted this job. A socket that cannot be written to is
// dropped: the hub treats a lost socket as normal, and a fake that kept a dead one would pile up
// descriptors over a long session.
func (f *fake) emit(current *job, kind string, data map[string]any) {
	payload, err := json.Marshal(map[string]any{"type": kind, "data": data})
	if err != nil {
		return
	}

	f.mu.Lock()
	conn := f.sockets[current.clientID]
	f.mu.Unlock()
	if conn == nil {
		return
	}
	if err := conn.writeText(payload); err != nil {
		f.forgetSocket(conn)
	}
}

func (f *fake) forgetSocket(conn *wsConn) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for clientID, existing := range f.sockets {
		if existing == conn {
			delete(f.sockets, clientID)
		}
	}
}

// noteUnknownClassesLocked records the class types the catalogue does not list.
//
// It takes no lock of its own because `submit` already holds one, and Go's mutex is not reentrant:
// locking here too deadlocked the first submission and with it every later request. The `Locked`
// suffix is the package's way of saying whose lock the caller is under.
func (f *fake) noteUnknownClassesLocked(graph workflow.Graph) {
	for _, id := range graph.IDs() {
		node, ok := graph.NodeAt(id)
		if !ok {
			continue
		}
		classType := node.ClassType()
		if classType != "" && !f.catalogue.classes[classType] {
			f.unknownClasses[classType] = true
		}
	}
}

// history returns the record /history/{id} answers with: the entry once the job is over, nothing
// while it is still running.
func (f *fake) history(id string) map[string]any {
	f.mu.Lock()
	current, ok := f.jobs[id]
	if !ok {
		f.mu.Unlock()
		return nil
	}
	if current.state != stateDone && current.state != stateFailed {
		f.mu.Unlock()
		return nil
	}
	outputs := current.outputs
	failMessage := current.failMessage
	failed := current.state == stateFailed
	number := current.number
	clientID := current.clientID
	graph := current.graph
	submittedAt := current.submittedAt
	f.mu.Unlock()

	status := map[string]any{"completed": !failed, "status_str": "success"}
	if failed {
		// ComfyUI's failure shape: status_str "error" and a messages list. The nested array is what
		// the real server sends, and the inner map carries `message` because that is the key the
		// runner's message extraction reads — without it the failure would surface as a dump of the
		// whole payload.
		status["completed"] = false
		status["status_str"] = "error"
		status["messages"] = []any{[]any{"execution_error", map[string]any{
			"prompt_id":      id,
			"node_id":        outputNodeID(graph),
			"node_type":      "FakeComfyError",
			"exception_type": "FakeComfyError",
			"message":        failMessage,
		}}}
	}

	return map[string]any{
		id: map[string]any{
			"prompt":    []any{graph, map[string]any{"client_id": clientID}},
			"number":    number,
			"outputs":   outputs,
			"status":    status,
			"meta":      map[string]any{},
			"startTime": submittedAt.UnixMilli(),
		},
	}
}

// store records an upload so /view can serve it back.
func (f *fake) store(file *fakeFile) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uploads[fileKey(file.Type, file.Subfolder, file.Filename)] = file
}

// lookup finds a file by the way /view addresses it: uploads first, then anything a run produced.
func (f *fake) lookup(kind, subfolder, filename string) *fakeFile {
	f.mu.Lock()
	defer f.mu.Unlock()
	if file, ok := f.uploads[fileKey(kind, subfolder, filename)]; ok {
		return file
	}
	for _, current := range f.jobs {
		for _, file := range current.files {
			if fileKey(file.Type, file.Subfolder, file.Filename) == fileKey(kind, subfolder, filename) {
				return file
			}
		}
	}
	return nil
}

// reset drops every job and upload, which is what a clean session starts from.
func (f *fake) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, current := range f.jobs {
		if current.cancel != nil {
			current.cancel()
		}
	}
	f.jobs = map[string]*job{}
	f.uploads = map[string]*fakeFile{}
	f.order = 0
	f.unknownClasses = map[string]bool{}
}

// snapshot is what GET /_fake/state answers with.
func (f *fake) snapshot() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()

	jobs := make([]map[string]any, 0, len(f.jobs))
	for _, current := range f.jobs {
		jobs = append(jobs, map[string]any{
			"id":          current.id,
			"number":      current.number,
			"clientId":    current.clientID,
			"kind":        string(current.kind),
			"state":       string(current.state),
			"steps":       current.plan.Total,
			"submittedAt": current.submittedAt,
			"finishedAt":  current.finishedAt,
			"files":       fileNames(current.files),
			"error":       current.failMessage,
		})
	}
	unknown := make([]string, 0, len(f.unknownClasses))
	for class := range f.unknownClasses {
		unknown = append(unknown, class)
	}
	sort.Strings(unknown)

	return map[string]any{
		"uptimeSeconds":   int64(time.Since(f.startedAt).Seconds()),
		"root":            f.root,
		"workflowsDir":    f.opts.WorkflowsDir,
		"classes":         len(f.catalogue.classes),
		"loras":           f.catalogue.loras(),
		"output":          f.opts.Output,
		"durationMs":      f.opts.Duration.Milliseconds(),
		"preview":         f.opts.Preview,
		"sockets":         len(f.sockets),
		"jobs":            jobs,
		"failSubmissions": f.failSubmissions,
		"failExecutions":  f.failExecutions,
		"unknownClasses":  unknown,
	}
}

func fileNames(files []*fakeFile) []string {
	out := make([]string, 0, len(files))
	for _, file := range files {
		out = append(out, file.Filename)
	}
	return out
}

// announce prints what is running and how to point a server at it.
//
// It states the video limitation on purpose. A test server that silently returns a file no player
// can open is how an afternoon goes missing, so the banner says which artifacts are real and which
// are placeholders before anyone starts trusting the pictures.
func (f *fake) announce() {
	fmt.Printf("fakecomfy listening on http://%s\n", f.opts.Addr)
	fmt.Printf("  point a server at it with:  COMFY_URL=http://%s\n", f.opts.Addr)
	fmt.Printf("  node catalogue: %d class(es) from %s\n", len(f.catalogue.classes), f.opts.WorkflowsDir)
	fmt.Printf("  fake root:      %s\n", f.root)
	fmt.Printf("  one render:     %s, output %s\n", f.opts.Duration, describeOutput(f.opts))
	if warning := f.videoCaveat(); warning != "" {
		fmt.Printf("  note:           %s\n", warning)
	}
	fmt.Printf("  inspect it:     curl -s http://%s/_fake/state\n", f.opts.Addr)
	for _, warning := range f.catalogueWarnings {
		fmt.Printf("  warning:        %s\n", warning)
	}
}

// describeOutput names what a run produces, so the banner agrees with the behaviour.
func describeOutput(opts *options) string {
	if kind := strings.TrimSpace(opts.Output); kind != "" {
		return kind + " (forced)"
	}
	return "read off each graph's save node"
}

// videoCaveat reports the one artifact the fake cannot make real.
func (f *fake) videoCaveat() string {
	if f.opts.VideoFile != "" {
		return ""
	}
	if strings.EqualFold(strings.TrimSpace(f.opts.Output), "audio") {
		return ""
	}
	return "video outputs are placeholders unless -video-file names a real clip"
}

func (f *fake) log(format string, args ...any) {
	if !f.opts.Verbose {
		return
	}
	fmt.Printf("fakecomfy "+format+"\n", args...)
}

// resolveKind decides what a run produces: the override when one was given, otherwise the graph's
// own save node.
func (o *options) resolveKind(graph workflow.Graph) mediaKind {
	switch strings.ToLower(strings.TrimSpace(o.Output)) {
	case "video":
		return kindVideo
	case "audio":
		return kindAudio
	case "image":
		return kindImage
	}
	return kindForGraph(graph)
}

// overrideFor returns the replacement file the operator pointed at one kind, if any.
func (o *options) overrideFor(kind mediaKind) string {
	switch kind {
	case kindVideo:
		return o.VideoFile
	case kindAudio:
		return o.AudioFile
	default:
		return o.ImageFile
	}
}

// filenamePrefix reads the save node's own prefix, so the name a run writes is the name the graph
// asked for rather than something invented.
func filenamePrefix(graph workflow.Graph) string {
	node, ok := graph.NodeAt(outputNodeID(graph))
	if !ok {
		return "ComfyUI"
	}
	inputs := node.Inputs()
	for _, key := range []string{"filename_prefix", "filename", "file_prefix"} {
		if value, ok := inputs[key].(string); ok && strings.TrimSpace(value) != "" {
			return path.Base(strings.TrimSpace(value))
		}
	}
	return "ComfyUI"
}

// outputNodeID picks the node that saves, which is also the node a preview is attributed to.
func outputNodeID(graph workflow.Graph) string {
	for _, id := range graph.IDs() {
		node, ok := graph.NodeAt(id)
		if !ok {
			continue
		}
		switch node.ClassType() {
		case "SaveImage", "ImageSave", "PreviewImage", "SaveAnimatedPNG", "SaveWEBM",
			"VHS_VideoCombine", "SaveVideo", "SaveVideoWithAudio", "SaveMP4", "SaveWebM",
			"SaveAnimatedWEBP", "SaveAudioAdvanced", "SaveAudio", "SaveMP3", "SaveFLAC", "SaveWAV":
			return id
		}
	}
	if ids := graph.IDs(); len(ids) > 0 {
		return ids[len(ids)-1]
	}
	return "0"
}

// outputKeyFor is the history output key one kind is written under.
func outputKeyFor(kind mediaKind) string {
	switch kind {
	case kindVideo:
		// VHS_VideoCombine names its output `gifs` whatever the container is, and that is the key
		// the shipped video graphs are wired against.
		return "gifs"
	case kindAudio:
		return "audio"
	default:
		return "images"
	}
}

func fileKey(kind, subfolder, filename string) string {
	return kind + ":" + subfolder + ":" + filename
}

func randomToken() string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	buffer := make([]byte, 6)
	if _, err := rand.Read(buffer); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	for i := range buffer {
		buffer[i] = alphabet[int(buffer[i])%len(alphabet)]
	}
	return string(buffer)
}
