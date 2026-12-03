// Package task implements the asynchronous job store used for video generation.
//
// Video runs for minutes, so the canvas gets a job id immediately and polls. The
// store persists to data/tasks.json and reloads on boot, which is why it also has
// to reconcile records whose output file vanished while the server was down.
package task

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"comfyloft/internal/logx"
	"comfyloft/internal/util"
)

// Terminal statuses never change again.
var terminalStatuses = map[string]bool{"completed": true, "failed": true, "cancelled": true}

// Objects a run can produce. The object travels with the record so the queue, the
// reconciliation pass and the wire projection do not have to assume video.
const (
	ObjectImage = "image"
	ObjectVideo = "video"
	ObjectAudio = "audio"
	ObjectText  = "text"
)

// defaultMimeType is the fallback when a run reports no MIME type of its own.
func defaultMimeType(object string) string {
	switch object {
	case ObjectImage:
		return "image/png"
	case ObjectAudio:
		return "audio/mpeg"
	case ObjectText:
		return "text/plain"
	default:
		return "video/mp4"
	}
}

// TaskOutput is one artifact a finished run produced, and the record of where its bytes are. A run
// normally has one; an image request with count > 1 has several, and the canvas shows them as a batch.
//
// It names the file, not an address: the URL a browser fetches is built by the route that serves it
// (`runOutputs`), from the canvas the run belongs to, so the record cannot carry a stale host and a
// canvas's files never move between canvases.
type TaskOutput struct {
	Index    int    `json:"index"`
	File     string `json:"file"`
	MimeType string `json:"mimeType"`
	Bytes    int64  `json:"bytes"`
}

// Task is one queued generation job.
type Task struct {
	ID string `json:"id"`
	// Canvas is the canvas the run belongs to: its outputs are written there, and that is where the
	// URLs below point. Empty on records written before runs were canvas-scoped.
	Canvas      string         `json:"canvas,omitempty"`
	Object      string         `json:"object"`
	Status      string         `json:"status"`
	Progress    float64        `json:"progress"`
	Model       string         `json:"model"`
	Request     map[string]any `json:"request"`
	CreatedAt   string         `json:"createdAt"`
	StartedAt   *string        `json:"startedAt,omitempty"`
	UpdatedAt   string         `json:"updatedAt"`
	CompletedAt *string        `json:"completedAt"`
	PromptID    *string        `json:"promptId"`
	// Resumed marks a task the server picked up again after restarting: it was submitted, the render kept
	// going on ComfyUI, and only the watching was lost. The canvas reads it to say "waiting for the result,
	// progress unavailable" instead of showing a progress bar that will not move (#236).
	Resumed bool `json:"resumed,omitempty"`
	// Outputs is the artifact list: the only statement of what a run wrote. A run that produced one
	// file has a list of one — there is no second, single-file field to keep in step with it, and the
	// address a file is served at is derived from these paths by the route that serves them.
	Outputs []TaskOutput `json:"outputs,omitempty"`
	Error   *string      `json:"error"`
	// Ask names whoever is waiting to be told how this run went — the agent session that called
	// `generate`, and the node it asked about. Nil for a run the user started: nobody has to be told
	// about their own button (docs/decisions.md #225).
	Ask *Ask `json:"ask,omitempty"`
	// Notified records that the question above has been answered, and it is written down because the answer
	// is owed until it is paid: a run can end while nobody is listening — the panel is closed, the server is
	// restarting — and the session it names is exactly the thing that comes back later (docs/decisions.md
	// #285). Absent on runs nobody asked about.
	Notified bool `json:"notified,omitempty"`
	// Structured failure, kept alongside the human-readable message so a caller can
	// react to a code instead of parsing text. Absent on success.
	ErrorCode    *string `json:"errorCode,omitempty"`
	ErrorDetails any     `json:"errorDetails,omitempty"`
	ErrorStatus  int     `json:"errorStatus,omitempty"`

	// Cancellation plumbing, never serialized.
	cancelled  bool
	cancelFunc context.CancelFunc
	// reported records that the finish hook has been fired for this task. Never serialized: it guards one
	// run against being *handed to the hook* twice, which is a different thing from being delivered
	// (`Notified`) — a hook that found nobody to tell leaves the answer owed.
	reported bool
}

// Ask is the agent that asked for a run: the session to tell, and the node it asked about.
//
// The session is a name, not a process: the agent it belongs to may be a different process by the time
// the run ends (a reloaded page replays the conversation into a new one), and the name is what survives
// that. An empty session is nobody to tell.
type Ask struct {
	Session string `json:"session"`
	Node    string `json:"node,omitempty"`
}

// CodedFailure is a failure that carries a stable, machine-readable code. The task
// store persists it without importing the package that produced the error.
type CodedFailure interface {
	error
	FailureCode() string
	FailureDetails() any
}

// Update is one progress tick from the runner.
type Update struct {
	Progress float64
	PromptID string
}

// Result is what a finished job produces: one file per output, in request order.
type Result struct {
	Outputs  []ResultFile
	PromptID string
}

// ResultFile is one artifact of a Result, before it is written to disk.
type ResultFile struct {
	Buffer   []byte
	Ext      string
	MimeType string
}

// RunFunc performs the work of one task.
type RunFunc func(task *Task, progress func(Update), ctx context.Context) (*Result, error)

// queuedTask is a task waiting its turn together with the work that was submitted for it.
//
// They travel as one thing because the work is not a function of the record. The graph, its parameters, the
// model and the timeout came from the request that created the task (`submitRun` closes over its `runSpec`),
// and nothing on the record names them. Kept apart, the pump that finished one task would run the next one
// with the first one's graph — which is what this pair is here to make impossible (#372).
type queuedTask struct {
	task *Task
	run  RunFunc
}

// Store is the job queue and its on-disk record.
type Store struct {
	// dataDir is what the index (`file`) sits in. No path here is built from it; it is kept so a reader —
	// the test that proves a record list survives a restart — can open a second store over the same place.
	dataDir string
	logger  *logx.Logger

	mu           sync.RWMutex
	tasks        map[string]*Task
	queue        []*queuedTask
	running      bool
	onFinish     func(*Task)
	persistTimer *time.Timer
	persistMu    sync.Mutex
	filesDirFor  func(canvasID string) (string, error)
	file         string

	// Shutdown plumbing so Close can stop the debounced writer and wait for workers.
	closed    chan struct{}
	closeOnce sync.Once
	workerWG  sync.WaitGroup
}

// Options configures a Store.
type Options struct {
	DataDir string
	// FilesDirFor resolves the directory a canvas keeps its files in. Outputs are written there, so a
	// run's artifacts live beside the document that names them (docs/decisions.md #156).
	FilesDirFor func(canvasID string) (string, error)
	Logger      *logx.Logger
}

// New builds a store over the task index. It owns no media directory: the canvases do. How long its
// records are kept is not its decision either — the caller says so when it prunes (`Cleanup`).
func New(opts Options) (*Store, error) {
	if opts.FilesDirFor == nil {
		return nil, errors.New("task: FilesDirFor is required")
	}
	return &Store{
		dataDir:     opts.DataDir,
		logger:      opts.Logger,
		tasks:       map[string]*Task{},
		closed:      make(chan struct{}),
		filesDirFor: opts.FilesDirFor,
		file:        filepath.Join(opts.DataDir, "tasks.json"),
	}, nil
}

// Load restores persisted tasks and reconciles them against the output directory.
func (s *Store) Load() {
	data, err := os.ReadFile(s.file)
	if err != nil {
		// First run: no tasks.json yet.
		return
	}
	var document struct {
		Tasks []*Task `json:"tasks"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		s.logger.Warn("failed to read the task records: %s", err)
		return
	}

	s.mu.Lock()
	for _, task := range document.Tasks {
		if task == nil || task.ID == "" {
			continue
		}
		s.reconcileLocked(task)
		s.tasks[task.ID] = task
	}
	s.mu.Unlock()

	s.persistNow()
}

// reconcileLocked repairs a record that no longer matches the filesystem.
//
// A record and its files are two writes, so a crash between them leaves a record claiming a completion
// the disk has no bytes for — or bytes the record never named, which is the same lie seen from the other
// side. Both are answered from the one question, *are all the files this record names there?*: the files
// are what the canvas will be asked to show, so when the two disagree it is the status that changes.
// A record with no artifacts at all has nothing to be present, and is not a completion.
func (s *Store) reconcileLocked(task *Task) {
	if outputsPresent(task) {
		if task.Status != "completed" {
			task.Status = "completed"
			task.Progress = 1
			task.Error = nil
			completed := util.NowIso()
			task.CompletedAt = &completed
		}
		return
	}
	if task.Status == "running" || task.Status == "queued" {
		// Submitted to ComfyUI: the render belongs to ComfyUI and did not stop because this process did.
		// The only thing lost is the goroutine that was watching, so the task stays as it was and the
		// server re-attaches to it (`resumeInterruptedRuns`). A task that never got a prompt id is a
		// different thing: nothing was submitted, so nothing can be picked up (#236).
		if task.PromptID != nil && *task.PromptID != "" {
			task.Resumed = true
			task.UpdatedAt = util.NowIso()
			return
		}
		task.Status = "failed"
		message := "the server restarted before the task finished"
		task.Error = &message
		completed := util.NowIso()
		task.CompletedAt = &completed
		return
	}
	if task.Status == "completed" {
		// The record claims a finished run and the disk disagrees. Which half of the claim broke is
		// worth saying: the files it named are gone, or it never named any and produced nothing.
		message := "the output files this run produced are gone"
		if len(task.Outputs) == 0 {
			message = "this run produced no output"
		}
		task.Status = "failed"
		task.Error = &message
		completed := util.NowIso()
		task.CompletedAt = &completed
	}
}

// outputsPresent is whether every artifact the record names is on disk. A record that names nothing
// is not a completion: the list is the only statement of what a run wrote (#156), and reconciliation
// reads that statement rather than searching the canvas directory for files that happen to be there.
func outputsPresent(task *Task) bool {
	if len(task.Outputs) == 0 {
		return false
	}
	for _, output := range task.Outputs {
		if output.File == "" || !util.Exists(output.File) {
			return false
		}
	}
	return true
}

// Create registers a new queued task. The object says what the run produces, which is what decides the
// fallback MIME type of a file the graph did not name. `ask` is the agent waiting to be told how it went,
// or nil for a run the user started.
//
// The returned record is the live one the queue will mutate: read it through Get when the value is
// about to be serialised, or the read races the worker.
func (s *Store) Create(canvasID, object, model string, request map[string]any, ask *Ask) *Task {
	now := util.NowIso()
	task := &Task{
		ID:        util.RandomID("task_"),
		Canvas:    canvasID,
		Object:    object,
		Status:    "queued",
		Progress:  0,
		Model:     model,
		Request:   request,
		Ask:       ask,
		CreatedAt: now,
		UpdatedAt: now,
	}
	s.mu.Lock()
	s.tasks[task.ID] = task
	s.mu.Unlock()
	s.persistNow()
	return task
}

// Resume hands a task that was already submitted back to the queue, by id.
//
// It takes an id rather than a task because the records that outlive a restart are read out of the store as
// snapshots (`Get`, `List`) — the copies callers see. Enqueuing one of those runs the job and updates the copy:
// the output file is written, and the record on disk stays `running` for ever, which is exactly what a resume
// must not do. The live task is looked up here, so the pump is updating the one the store serves (#236).
func (s *Store) Resume(id string, run RunFunc) *Task {
	s.mu.Lock()
	task, ok := s.tasks[id]
	s.mu.Unlock()
	if !ok {
		return nil
	}
	s.Enqueue(task, run)
	return task
}

// Enqueue schedules a task; tasks run one at a time, like the old implementation.
//
// The work goes in with the task rather than being looked up later: see `queuedTask`.
func (s *Store) Enqueue(task *Task, run RunFunc) {
	s.mu.Lock()
	s.queue = append(s.queue, &queuedTask{task: task, run: run})
	s.mu.Unlock()
	s.startPump()
}

// SetOnFinish names what to do when a run ends, whether it worked, failed or was cancelled.
//
// It is set once, before the server serves anything, and it is called at most once per run: from the
// worker that unwound it, or from the cancel that took it out of the queue or stopped it mid-flight —
// whichever reached a terminal status first. A run the server finds already finished at startup is not
// handed to the hook, because there is nobody to call: its notice is owed instead, and the session it
// names collects it when it opens (`OwedTo`, docs/decisions.md #285).
func (s *Store) SetOnFinish(fn func(*Task)) {
	s.mu.Lock()
	s.onFinish = fn
	s.mu.Unlock()
}

// finishedLocked marks one task as handed to the hook and answers with the snapshot to hand over, or nil
// when it was already handed over. Called with the lock held, at every place a task leaves the queue.
func (s *Store) finishedLocked(task *Task) *Task {
	if task.reported {
		return nil
	}
	task.reported = true
	return task.snapshot()
}

// MarkNotified records that the agent waiting on this run has been told how it went.
//
// It is the last step of the notice and the only place the debt is cleared, so a `Tell` that found nobody
// listening (`onRunFinished` logs it) leaves the run owed, and the session it names collects it the next
// time it is open (docs/decisions.md #285).
func (s *Store) MarkNotified(id string) {
	s.mu.Lock()
	task, ok := s.tasks[id]
	if !ok || task.Notified {
		s.mu.Unlock()
		return
	}
	task.Notified = true
	s.mu.Unlock()
	s.schedulePersist()
}

// OwedTo answers with the finished runs whose agent has not been told yet, oldest first.
//
// The order is the order they ended, because two notices about one turn read as a story in that order and
// as a riddle in any other.
func (s *Store) OwedTo(session string) []*Task {
	s.mu.RLock()
	owed := make([]*Task, 0)
	for _, task := range s.tasks {
		if task.Ask == nil || task.Ask.Session != session || task.Notified || !terminalStatuses[task.Status] {
			continue
		}
		owed = append(owed, task.snapshot())
	}
	s.mu.RUnlock()
	sort.SliceStable(owed, func(i, j int) bool { return owed[i].CreatedAt < owed[j].CreatedAt })
	return owed
}

// finish hands one finished task to the hook, outside the lock and off the worker: telling an agent
// about a run is a write into another process, and the queue behind it has work to do.
func (s *Store) finish(task *Task) {
	if task == nil {
		return
	}
	s.mu.RLock()
	onFinish := s.onFinish
	s.mu.RUnlock()
	if onFinish == nil {
		return
	}
	select {
	case <-s.closed:
		// Shutting down: the agents go with the server, so there is nobody left to tell.
		return
	default:
	}
	go onFinish(task)
}

// startPump runs the queue worker in a tracked goroutine so Close can wait for it. It takes no work to
// do: the queue holds the task and its work together, and whichever pump reaches the queue picks up
// whichever pair is at the front of it.
func (s *Store) startPump() {
	s.workerWG.Add(1)
	go func() {
		defer s.workerWG.Done()
		s.pump()
	}()
}

// Close stops background persistence and flushes the task list.
//
// Without it the debounced writer can fire after the data directory is considered
// finished with (a test teardown, or a rapid restart), and shutdown has no way to
// know the queue went quiet. The wait is bounded so a long video job cannot hold exit.
func (s *Store) Close() {
	s.closeOnce.Do(func() { close(s.closed) })

	drained := make(chan struct{})
	go func() {
		s.workerWG.Wait()
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(2 * time.Second):
		if s.logger != nil {
			s.logger.Warn("a task was still running at shutdown; skipped waiting for it")
		}
	}

	s.persistMu.Lock()
	if s.persistTimer != nil {
		s.persistTimer.Stop()
		s.persistTimer = nil
	}
	s.persistMu.Unlock()
	s.PersistNow()
}

// pump drains the queue serially. ComfyUI is a single GPU, so parallel jobs would
// only fight over VRAM.
func (s *Store) pump() {
	select {
	case <-s.closed:
		return
	default:
	}

	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return
	}
	if len(s.queue) == 0 {
		s.mu.Unlock()
		return
	}
	item := s.queue[0]
	s.queue = s.queue[1:]
	task := item.task
	s.running = true
	ctx, cancel := context.WithCancel(context.Background())
	task.cancelFunc = cancel
	task.Status = "running"
	task.Progress = 0.02
	task.UpdatedAt = util.NowIso()
	startedAt := task.UpdatedAt
	task.StartedAt = &startedAt
	s.mu.Unlock()
	s.schedulePersist()

	result, err := s.runGuarded(item.run, task, func(update Update) {
		s.mu.Lock()
		if update.Progress > task.Progress {
			task.Progress = update.Progress
		}
		if update.PromptID != "" {
			promptID := update.PromptID
			task.PromptID = &promptID
		}
		task.UpdatedAt = util.NowIso()
		s.mu.Unlock()
		s.schedulePersist()
	}, ctx)
	cancel()

	s.mu.Lock()
	if task.cancelled {
		task.Status = "cancelled"
		message := "task cancelled"
		task.Error = &message
	} else if err != nil {
		message := err.Error()
		task.Status = "failed"
		task.Error = &message
		var coded CodedFailure
		if errors.As(err, &coded) {
			code := coded.FailureCode()
			task.ErrorCode = &code
			task.ErrorDetails = coded.FailureDetails()
		}
		var statusCoded interface{ StatusCode() int }
		if errors.As(err, &statusCoded) {
			task.ErrorStatus = statusCoded.StatusCode()
		}
		completed := util.NowIso()
		task.CompletedAt = &completed
		s.logger.Warn("task %s failed: %s", task.ID, message)
	} else if result == nil || len(result.Outputs) == 0 {
		message := "the run produced no output file"
		task.Status = "failed"
		task.Error = &message
		completed := util.NowIso()
		task.CompletedAt = &completed
		s.logger.Warn("task %s failed: %s", task.ID, message)
	} else {
		outputs, saveErr := s.saveOutputs(task.Canvas, task.ID, task.Object, result.Outputs)
		if saveErr != nil {
			message := "failed to write the output file: " + saveErr.Error()
			task.Status = "failed"
			task.Error = &message
			completed := util.NowIso()
			task.CompletedAt = &completed
			s.logger.Warn("task %s failed: %s", task.ID, message)
		} else {
			task.Status = "completed"
			task.Progress = 1
			if result.PromptID != "" {
				promptID := result.PromptID
				task.PromptID = &promptID
			}
			task.Outputs = outputs
			completed := util.NowIso()
			task.CompletedAt = &completed
		}
	}
	task.UpdatedAt = util.NowIso()
	task.cancelFunc = nil
	task.cancelled = false
	s.running = false
	finished := s.finishedLocked(task)
	s.mu.Unlock()

	s.persistNow()
	s.finish(finished)
	s.startPump()
}

// runGuarded runs one job and turns a panic in it into that job's failure.
//
// A panic in a worker goroutine is not one failed job: Go has no per-goroutine recovery, so it takes the
// process — every canvas, every other run, and the queue with it. The run is the one place here that
// executes code shaped by data (a graph, its parameters, ComfyUI's answers), so it is the one place worth
// guarding: the failure is recorded against the task and the pump moves on to the next one.
func (s *Store) runGuarded(run RunFunc, task *Task, progress func(Update), ctx context.Context) (result *Result, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			s.logger.Warn("task %s panicked: %v", task.ID, recovered)
			result, err = nil, fmt.Errorf("the run panicked: %v", recovered)
		}
	}()
	return run(task, progress, ctx)
}

// snapshot copies a task so callers can read it without racing the worker.
//
// Handing out the live pointer was a data race: /api/tasks and the run status
// endpoints serialise task fields while the queue goroutine updates progress.
func (t *Task) snapshot() *Task {
	if t == nil {
		return nil
	}
	copied := *t
	return &copied
}

// Get returns a snapshot of a task by id.
func (s *Store) Get(id string) *Task {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.tasks[id].snapshot()
}

// List returns snapshots of all tasks, newest first.
func (s *Store) List() []*Task {
	s.mu.RLock()
	out := make([]*Task, 0, len(s.tasks))
	for _, task := range s.tasks {
		out = append(out, task.snapshot())
	}
	s.mu.RUnlock()
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	return out
}

// Cancel stops a queued or running task.
func (s *Store) Cancel(id string) *Task {
	s.mu.Lock()
	task, ok := s.tasks[id]
	if !ok {
		s.mu.Unlock()
		return nil
	}
	if terminalStatuses[task.Status] {
		s.mu.Unlock()
		return task.snapshot()
	}
	task.cancelled = true
	for index, queued := range s.queue {
		if queued.task == task {
			s.queue = append(s.queue[:index], s.queue[index+1:]...)
			break
		}
	}
	// A cancel is reflected immediately, whether the run is still queued or already running: the
	// caller asked for it, and the worker unwinds on its own. Waiting for the worker would make
	// DELETE report "running" for a run the caller just cancelled.
	wasActive := task.Status == "queued" || task.Status == "running"
	cancelFunc := task.cancelFunc
	if wasActive {
		task.Status = "cancelled"
		message := "task cancelled"
		task.Error = &message
		now := util.NowIso()
		if task.CompletedAt == nil {
			task.CompletedAt = &now
		}
		task.UpdatedAt = now
	}
	// The worker that is still unwinding will call this again and be told it is done: a run is reported
	// once, and a cancel of a queued job has no worker at all to report it.
	finished := s.finishedLocked(task)
	s.mu.Unlock()

	if cancelFunc != nil {
		cancelFunc()
	}
	if wasActive {
		s.persistNow()
	}
	s.finish(finished)
	return s.Get(id)
}

// OutputPath returns the on-disk path of one output of a finished task, or "" when it is
// missing or outside the output directory.
func (s *Store) OutputPath(canvasID, id string, index int) string {
	s.mu.RLock()
	stored, ok := s.tasks[id]
	s.mu.RUnlock()
	if !ok {
		return ""
	}
	files := stored.Outputs
	if index < 0 || index >= len(files) {
		return ""
	}
	return s.withinOutput(canvasID, files[index].File)
}

// withinOutput resolves a path and refuses anything outside the canvas's files directory.
func (s *Store) withinOutput(canvasID, path string) string {
	dir, err := s.filesDirFor(canvasID)
	if err != nil {
		return ""
	}
	resolved, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	root, err := filepath.Abs(dir)
	if err != nil {
		return ""
	}
	if !within(root, resolved) || !util.Exists(resolved) {
		return ""
	}
	return resolved
}

// saveOutputs writes every artifact of a run and records where each one landed.
//
// Names are `<id>.<ext>` for the first output and `<id>-2.<ext>` after that. Nothing reads the name
// back — the record holds every path — so the pattern is there for a person looking at a canvas
// directory, who can then see which files one run made.
func (s *Store) saveOutputs(canvasID, id, object string, files []ResultFile) ([]TaskOutput, error) {
	dir, err := s.filesDirFor(canvasID)
	if err != nil {
		return nil, err
	}
	outputs := make([]TaskOutput, 0, len(files))
	for index, file := range files {
		stem := id
		if index > 0 {
			stem = id + "-" + strconv.Itoa(index+1)
		}
		filename := stem + "." + defaultExt(file.Ext)
		target := filepath.Join(dir, filename)
		if err := os.WriteFile(target, file.Buffer, 0o644); err != nil {
			return nil, err
		}
		mimeType := file.MimeType
		if mimeType == "" {
			mimeType = defaultMimeType(object)
		}
		outputs = append(outputs, TaskOutput{
			Index:    index,
			File:     target,
			MimeType: mimeType,
			Bytes:    int64(len(file.Buffer)),
		})
	}
	return outputs, nil
}

// FileNames lists the files this canvas's runs still refer to: every artifact they produced and every
// upload they consumed.
//
// It is a garbage-collection root, alongside the canvas document (#156). Older than the document and
// weaker: task records expire, and when they do their say over a file expires with them.
func (s *Store) FileNames(canvasID string) []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	seen := map[string]struct{}{}
	for _, task := range s.tasks {
		if task.Canvas != canvasID {
			continue
		}
		for _, output := range task.Outputs {
			if output.File != "" {
				seen[filepath.Base(output.File)] = struct{}{}
			}
		}
		// The request names its inputs by upload id, which is a file name.
		if media, ok := task.Request["media"].(map[string]any); ok {
			collectMediaNames(media, seen)
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// collectMediaNames walks a media map: role → id, or role → [ids].
func collectMediaNames(value any, into map[string]struct{}) {
	switch typed := value.(type) {
	case string:
		if typed != "" {
			into[filepath.Base(typed)] = struct{}{}
		}
	case []any:
		for _, item := range typed {
			collectMediaNames(item, into)
		}
	case []string:
		for _, item := range typed {
			if item != "" {
				into[filepath.Base(item)] = struct{}{}
			}
		}
	case map[string]any:
		for _, item := range typed {
			collectMediaNames(item, into)
		}
	}
}

// PersistNow writes the task list synchronously.
func (s *Store) PersistNow() { s.persistNow() }

func (s *Store) persistNow() {
	s.mu.RLock()
	payload := struct {
		Version   int     `json:"version"`
		UpdatedAt string  `json:"updatedAt"`
		Tasks     []*Task `json:"tasks"`
	}{Version: 1, UpdatedAt: util.NowIso(), Tasks: make([]*Task, 0, len(s.tasks))}
	for _, task := range s.tasks {
		// Snapshot under the lock: the worker mutates the live record, and marshalling it after
		// unlocking raced every progress update.
		payload.Tasks = append(payload.Tasks, task.snapshot())
	}
	s.mu.RUnlock()

	data, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		s.logger.Warn("failed to serialise tasks: %s", err)
		return
	}
	if err := util.WriteFileAtomic(s.file, append(data, '\n')); err != nil {
		s.logger.Warn("failed to save tasks: %s", err)
	}
}

// schedulePersist debounces writes so a progress-heavy job does not hammer the disk.
func (s *Store) schedulePersist() {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	if s.persistTimer != nil {
		return
	}
	s.persistTimer = time.AfterFunc(250*time.Millisecond, func() {
		s.persistMu.Lock()
		s.persistTimer = nil
		s.persistMu.Unlock()
		s.persistNow()
	})
}

// Cleanup removes finished tasks beyond the retention window or count, and answers with how many records
// went. The limits are the caller's to name — `config.TaskRetentionDays` and `config.MaxStoredTasks`,
// either `0` meaning unlimited — because this is the only place they are applied.
//
// Records only, never artifacts: a run's files belong to the canvas that holds it, and the canvas's own
// file collector (`canvas.Store.Sweep`) is what decides whether a file is still named by anything.
func (s *Store) Cleanup(retentionDays, maxTasks int) int {
	s.mu.Lock()
	var terminal []*Task
	for _, task := range s.tasks {
		if terminalStatuses[task.Status] {
			terminal = append(terminal, task)
		}
	}
	// Map iteration is randomized, so prune in a deterministic order: two tasks that
	// finished in the same millisecond must not make "which one is dropped" a coin flip.
	sort.SliceStable(terminal, func(i, j int) bool {
		left, right := taskTime(terminal[i]), taskTime(terminal[j])
		if left.Equal(right) {
			return terminal[i].ID < terminal[j].ID
		}
		return left.Before(right)
	})
	cutoff := time.Time{}
	if retentionDays > 0 {
		cutoff = time.Now().Add(-time.Duration(retentionDays) * 24 * time.Hour)
	}
	drop := map[string]*Task{}
	for _, task := range terminal {
		if !cutoff.IsZero() && taskTime(task).Before(cutoff) {
			drop[task.ID] = task
		}
	}
	if maxTasks > 0 {
		var remaining []*Task
		for _, task := range terminal {
			if _, dropped := drop[task.ID]; !dropped {
				remaining = append(remaining, task)
			}
		}
		sort.SliceStable(remaining, func(i, j int) bool {
			return taskTime(remaining[i]).Before(taskTime(remaining[j]))
		})
		for len(s.tasks)-len(drop) > maxTasks && len(remaining) > 0 {
			drop[remaining[0].ID] = remaining[0]
			remaining = remaining[1:]
		}
	}
	for id := range drop {
		delete(s.tasks, id)
	}
	removed := len(drop)
	s.mu.Unlock()

	if removed == 0 {
		return 0
	}
	s.persistNow()
	s.logger.Info("pruned %d task record(s); their files belong to the canvases", removed)
	return removed
}

func taskTime(task *Task) time.Time {
	for _, value := range []*string{task.CompletedAt, &task.UpdatedAt, &task.CreatedAt} {
		if value == nil || *value == "" {
			continue
		}
		if parsed := util.ParseIso(*value); !parsed.IsZero() {
			return parsed
		}
	}
	return time.Time{}
}

// within reports whether child is inside parent.
func within(parent, child string) bool {
	relative, err := filepath.Rel(parent, child)
	if err != nil || filepath.IsAbs(relative) {
		return false
	}
	if relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func defaultExt(ext string) string {
	if ext == "" {
		return "mp4"
	}
	return util.SafeFileName(ext)
}
