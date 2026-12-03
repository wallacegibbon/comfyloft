package generate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"time"

	"comfyloft/internal/comfy"
	"comfyloft/internal/httpx"
	"comfyloft/internal/logx"
	"comfyloft/internal/util"
	"comfyloft/internal/workflow"
)

// OutputFile is one retrieved artifact.
type OutputFile struct {
	Buffer    []byte
	MimeType  string
	Filename  string
	Subfolder string
	Type      string
	NodeID    string
}

// RunResult is the outcome of running one workflow.
type RunResult struct {
	PromptID string
	Files    []OutputFile
	Workflow workflow.Graph
}

// ProgressEvent reports coarse generation milestones.
type ProgressEvent struct {
	Phase    string
	PromptID string
	Progress float64
}

// RunOptions carries everything one generation needs.
type RunOptions struct {
	Entry                 *workflow.Entry
	Context               *workflow.Context
	RequestID             string
	LoraCatalog           []string
	ModelAliasFor         func(classType, input, value string) string
	TimeoutMs             int
	PollIntervalMs        int
	IncludePreviewOutputs bool
	OnProgress            func(ProgressEvent)
}

// Runner executes workflows against ComfyUI.
type Runner struct {
	comfy          *comfy.Client
	hub            *Hub
	logger         *logx.Logger
	timeoutMs      int
	pollIntervalMs int
	// unreachableBudget is how long a run may go without a word from ComfyUI before the watch gives up. A
	// poll that could not be made is not an answer (#234), but a ComfyUI that is gone is not a render that is
	// coming: without this, a machine that never comes back leaves the task running until a ceiling hours
	// away, and the agent waiting on it hears nothing in the meantime (#285).
	unreachableBudget time.Duration
}

// defaultUnreachableBudget is the silence a run forgives: longer than a restart, a redeploy or a dropped
// network takes, shorter than a person's patience.
const defaultUnreachableBudget = 5 * time.Minute

// NewRunner builds a runner. Defaults mirror the configuration defaults.
func NewRunner(client *comfy.Client, hub *Hub, logger *logx.Logger, timeoutMs, pollIntervalMs int) *Runner {
	if timeoutMs <= 0 {
		timeoutMs = 10 * 60 * 1000
	}
	if pollIntervalMs <= 0 {
		pollIntervalMs = 750
	}
	return &Runner{comfy: client, hub: hub, logger: logger, timeoutMs: timeoutMs, pollIntervalMs: pollIntervalMs, unreachableBudget: defaultUnreachableBudget}
}

// RunWorkflow parameterizes the graph, submits it, and waits for the outputs.
func (r *Runner) RunWorkflow(ctx context.Context, opts RunOptions) (*RunResult, error) {
	if ctx.Err() != nil {
		return nil, cancelled()
	}

	resolved := workflow.ResolveMode(opts.Entry, opts.Context.Mode)

	// Base-model parameters are baked into the entry when a variant was resolved;
	// request-level params win over them.
	params := opts.Context.Params
	if len(resolved.BaseModelParams) > 0 {
		merged := make(map[string]any, len(resolved.BaseModelParams)+len(opts.Context.Params))
		for key, value := range resolved.BaseModelParams {
			merged[key] = value
		}
		for key, value := range opts.Context.Params {
			merged[key] = value
		}
		params = merged
	}

	// bindings read params (frameMode, resolution, editCanvasSize), so the merged
	// view must be visible to them too.
	contextForBindings := *opts.Context
	contextForBindings.Params = params

	aliased := workflow.ApplyModelAliases(resolved.Workflow, opts.ModelAliasFor)
	bound, err := workflow.ApplyBindings(aliased, resolved, &contextForBindings)
	if err != nil {
		return nil, err
	}
	bound = workflow.ApplyMainModelFile(bound, resolved.MainModelFile)

	loraOptions := LoraOptions{Available: opts.LoraCatalog}
	if resolved.Lora != nil {
		loraOptions.Filter = resolved.Lora.Filter
		loraOptions.SourceNode = resolved.Lora.Source
		if resolved.Lora.Loader != "" {
			loraOptions.LoaderClass = resolved.Lora.Loader
		}
	}
	withLoras, applied, err := ApplyLoraChain(bound, params, loraOptions)
	if err != nil {
		return nil, err
	}
	if len(applied) > 0 {
		names := make([]string, 0, len(applied))
		for _, lora := range applied {
			names = append(names, fmt.Sprintf("%s@%g", path.Base(util.NormalizeSlashes(lora.Name)), lora.Strength))
		}
		r.logger.Info("LoRA %s: %s", resolved.Name, strings.Join(names, " -> "))
	}
	finalGraph := workflow.ApplyModelAliases(withLoras, opts.ModelAliasFor)

	clientID := util.RandomID("canvas-")
	// Previews are optional; a failed socket must not fail the request.
	r.hub.Ensure(ctx, clientID)

	submitted, err := r.comfy.Submit(ctx, finalGraph, clientID)
	if err != nil {
		return nil, err
	}
	promptID := submitted.PromptID
	r.hub.BindPrompt(clientID, promptID, opts.RequestID, EstimateStepPlan(finalGraph))

	r.emit(opts.OnProgress, ProgressEvent{Phase: "submitted", PromptID: promptID, Progress: 0.05})

	timeoutMs := opts.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = r.timeoutMs
	}
	pollInterval := opts.PollIntervalMs
	if pollInterval <= 0 {
		pollInterval = r.pollIntervalMs
	}

	history, err := r.waitForHistory(ctx, promptID, timeoutMs, pollInterval)
	if err != nil {
		return nil, err
	}
	r.emit(opts.OnProgress, ProgressEvent{Phase: "completed", PromptID: promptID, Progress: 0.65})

	files, err := r.downloadOutputs(ctx, collectOutputFiles(history, opts.IncludePreviewOutputs))
	if err != nil {
		return nil, err
	}
	r.emit(opts.OnProgress, ProgressEvent{Phase: "downloaded", PromptID: promptID, Progress: 0.95})
	return &RunResult{PromptID: promptID, Files: files, Workflow: finalGraph}, nil
}

// Collect re-attaches to a prompt that was submitted before the server restarted.
//
// ComfyUI is still working on it — or has finished it — and all the old process lost was the goroutine that
// was watching. So nothing is submitted here: the prompt id on the task record is enough to ask what happened
// and collect the result, which is the one thing a restart must not cost (#236).
//
// What is *not* recovered is the live progress: the step count and preview frames come from ComfyUI's socket
// bound to the process that submitted, so a resumed run reports no progress at all — and the task says so
// (`Resumed`), which is what the canvas shows instead of a progress bar that is not moving.
func (r *Runner) Collect(ctx context.Context, promptID string, opts RunOptions) (*RunResult, error) {
	timeoutMs := opts.TimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = r.timeoutMs
	}
	pollInterval := opts.PollIntervalMs
	if pollInterval <= 0 {
		pollInterval = r.pollIntervalMs
	}

	history, err := r.waitForHistory(ctx, promptID, timeoutMs, pollInterval)
	if err != nil {
		return nil, err
	}
	r.emit(opts.OnProgress, ProgressEvent{Phase: "completed", PromptID: promptID, Progress: 0.65})

	files, err := r.downloadOutputs(ctx, collectOutputFiles(history, opts.IncludePreviewOutputs))
	if err != nil {
		return nil, err
	}
	r.emit(opts.OnProgress, ProgressEvent{Phase: "downloaded", PromptID: promptID, Progress: 0.95})
	return &RunResult{PromptID: promptID, Files: files}, nil
}

// downloadOutputs fetches the files a finished run wrote, the one step every run ends with. Which run
// they belong to is the caller's to know — it holds the history it collected them from.
func (r *Runner) downloadOutputs(ctx context.Context, collected []collectedFile) ([]OutputFile, error) {
	if len(collected) == 0 {
		return nil, &httpx.Error{
			Status:  http.StatusBadGateway,
			Code:    "no_output_files",
			Message: "ComfyUI produced no output files",
		}
	}
	files := make([]OutputFile, 0, len(collected))
	for _, item := range collected {
		viewed, err := r.comfy.View(ctx, item.Filename, item.Subfolder, item.Type)
		if err != nil {
			return nil, err
		}
		mimeType := viewed.ContentType
		if strings.EqualFold(mimeType, "application/octet-stream") {
			mimeType = util.MimeFromFilename(item.Filename)
		}
		files = append(files, OutputFile{
			Buffer:    viewed.Body,
			MimeType:  mimeType,
			Filename:  path.Base(item.Filename),
			Subfolder: item.Subfolder,
			Type:      item.Type,
			NodeID:    item.NodeID,
		})
	}
	return files, nil
}

// waitForHistory polls /history until the job finishes, fails, or times out.
//
// An unanswered question is not an answer. ComfyUI going away — a restart, a redeploy, a dropped network —
// leaves the render exactly where it was, so a poll that could not be *made* is retried until the run's own
// timeout decides that waiting is no longer honest (#234). Before this, one bad request ended the task while
// ComfyUI went on rendering it: the user paid for a clip nobody would ever collect.
//
// What is not retried is a refusal that will not change — ComfyUI answering that it will not run this, which
// could be a malformed graph or a missing model. `comfyRefusalIsFinal` is where that line is.
func (r *Runner) waitForHistory(ctx context.Context, promptID string, timeoutMs, pollIntervalMs int) (map[string]any, error) {
	var deadline time.Time
	if timeoutMs > 0 {
		deadline = time.Now().Add(time.Duration(timeoutMs) * time.Millisecond)
	}
	poll := time.Duration(pollIntervalMs) * time.Millisecond
	var unreachable error
	var goneSince time.Time

	for {
		if ctx.Err() != nil {
			return nil, cancelled()
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			r.cancelPrompt(promptID)
			message := "generation timed out"
			if unreachable != nil {
				message = "generation timed out while ComfyUI could not be reached: " + unreachable.Error()
			}
			return nil, &httpx.Error{
				Status:  http.StatusGatewayTimeout,
				Code:    "generation_timeout",
				Message: message,
			}
		}
		// Silence with a reason: the run is over, and the agent waiting on it is told so instead of holding a
		// turn open until a timeout hours away. The prompt is left alone — ComfyUI may still be rendering it,
		// and a machine that comes back can finish what nobody is watching.
		if !goneSince.IsZero() && time.Since(goneSince) > r.unreachableBudget {
			return nil, &httpx.Error{
				Status:  http.StatusBadGateway,
				Code:    "comfy_unreachable",
				Message: fmt.Sprintf("ComfyUI could not be reached for %s, so this run cannot be watched to its end: %v", r.unreachableBudget.Round(time.Second), unreachable),
			}
		}

		history, err := r.comfy.History(ctx, promptID)
		if err != nil {
			if ctx.Err() != nil {
				return nil, cancelled()
			}
			if comfyRefusalIsFinal(err) {
				return nil, err
			}
			if unreachable == nil {
				r.logger.Warn("comfyui could not be asked about prompt %s, still trying: %s", promptID, err)
				goneSince = time.Now()
			}
			unreachable = err
			select {
			case <-time.After(poll):
			case <-ctx.Done():
				return nil, cancelled()
			}
			continue
		}
		unreachable = nil
		goneSince = time.Time{}
		if failure := historyError(history); failure != "" {
			return nil, executionFailure(failure)
		}
		if historyCompleted(history) {
			return history, nil
		}

		select {
		case <-time.After(poll):
		case <-ctx.Done():
			return nil, cancelled()
		}
	}
}

// comfyRefusalIsFinal says whether an error from ComfyUI is an answer rather than an outage.
//
// A 4xx is ComfyUI saying it will not run this — a graph it does not understand, a model it does not have —
// and asking again would get the same sentence. Everything else (a 5xx, a connection that never opened, a
// timeout) is the question not reaching it, which is what the caller waits through.
func comfyRefusalIsFinal(err error) bool {
	var comfyErr *comfy.Error
	if !errors.As(err, &comfyErr) {
		return false
	}
	status := comfyErr.HTTPStatus
	if status == 0 {
		status = comfyErr.Status
	}
	return status >= 400 && status < 500
}

// cancelPrompt asks ComfyUI to stop a job, using a detached context so that
// cancellation still reaches ComfyUI after the caller's context is already dead.
func (r *Runner) cancelPrompt(promptID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	r.comfy.Cancel(ctx, promptID)
}

// RunImage runs a workflow and returns the one picture it made.
//
// One run is one picture: a node holds one result, so there is no count to satisfy and no batch to loop
// over (#180). A graph that returns more than one image (a batch size baked into the export) is cut down to
// the first, which is the same rule RunVideo and RunAudio follow for their artifact.
func (r *Runner) RunImage(ctx context.Context, opts RunOptions) (*RunResult, error) {
	result, err := r.RunWorkflow(ctx, opts)
	if err != nil {
		return nil, err
	}
	for _, file := range result.Files {
		if strings.HasPrefix(strings.ToLower(file.MimeType), "image/") || isImageExtension(file.Filename) {
			return &RunResult{PromptID: result.PromptID, Files: []OutputFile{file}}, nil
		}
	}
	names := make([]string, 0, len(result.Files))
	for _, file := range result.Files {
		names = append(names, file.Filename)
	}
	encoded, _ := json.Marshal(names)
	return nil, &httpx.Error{
		Status:  http.StatusBadGateway,
		Code:    "no_image_output",
		Message: "the image workflow produced no image file",
		Details: string(encoded),
	}
}

// RunVideo runs a workflow and returns only the video artifact.
func (r *Runner) RunVideo(ctx context.Context, opts RunOptions) (*RunResult, error) {
	result, err := r.RunWorkflow(ctx, opts)
	if err != nil {
		return nil, err
	}
	for _, file := range result.Files {
		if strings.HasPrefix(strings.ToLower(file.MimeType), "video/") ||
			isVideoExtension(file.Filename) {
			return &RunResult{PromptID: result.PromptID, Files: []OutputFile{file}}, nil
		}
	}
	names := make([]string, 0, len(result.Files))
	for _, file := range result.Files {
		names = append(names, file.Filename)
	}
	encoded, _ := json.Marshal(names)
	return nil, &httpx.Error{
		Status:  http.StatusBadGateway,
		Code:    "no_video_output",
		Message: "the video workflow produced no video file (only images or animations)",
		Details: string(encoded),
	}
}

// RunAudio runs a workflow and returns only the audio artifact.
func (r *Runner) RunAudio(ctx context.Context, opts RunOptions) (*RunResult, error) {
	result, err := r.RunWorkflow(ctx, opts)
	if err != nil {
		return nil, err
	}
	for _, file := range result.Files {
		if strings.HasPrefix(strings.ToLower(file.MimeType), "audio/") ||
			isAudioExtension(file.Filename) {
			return &RunResult{PromptID: result.PromptID, Files: []OutputFile{file}}, nil
		}
	}
	names := make([]string, 0, len(result.Files))
	for _, file := range result.Files {
		names = append(names, file.Filename)
	}
	encoded, _ := json.Marshal(names)
	return nil, &httpx.Error{
		Status:  http.StatusBadGateway,
		Code:    "no_audio_output",
		Message: "the audio workflow produced no audio file (only images or videos)",
		Details: string(encoded),
	}
}

func isImageExtension(filename string) bool {
	switch strings.ToLower(path.Ext(filename)) {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp", ".tif", ".tiff", ".avif":
		return true
	}
	return false
}

func isVideoExtension(filename string) bool {
	switch strings.ToLower(path.Ext(filename)) {
	case ".mp4", ".webm", ".mov":
		return true
	}
	return false
}

func isAudioExtension(filename string) bool {
	switch strings.ToLower(path.Ext(filename)) {
	case ".mp3", ".flac", ".wav", ".ogg", ".opus", ".m4a", ".aac":
		return true
	}
	return false
}

// collectedFile is one output entry from a ComfyUI history record.
type collectedFile struct {
	Filename  string
	Subfolder string
	Type      string
	NodeID    string
}

// historyCompleted reports whether an execution finished successfully.
func historyCompleted(history map[string]any) bool {
	if history == nil {
		return false
	}
	status, _ := history["status"].(map[string]any)
	if completed, ok := status["completed"].(bool); ok && completed {
		return true
	}
	if state, _ := status["status_str"].(string); state == "success" {
		return true
	}
	outputs, _ := history["outputs"].(map[string]any)
	return len(outputs) > 0
}

// historyError extracts a failure message, if any.
func historyError(history map[string]any) string {
	if history == nil {
		return ""
	}
	status, _ := history["status"].(map[string]any)
	if state, _ := status["status_str"].(string); state != "error" {
		return ""
	}
	var parts []string
	if messages, ok := status["messages"].([]any); ok {
		for _, item := range messages {
			switch typed := item.(type) {
			case string:
				if typed != "" {
					parts = append(parts, typed)
				}
			case []any:
				for _, nested := range typed {
					if text := messageText(nested); text != "" {
						parts = append(parts, text)
					}
				}
			default:
				if text := messageText(typed); text != "" {
					parts = append(parts, text)
				}
			}
		}
	}
	joined := strings.Join(parts, "；")
	if joined == "" {
		return "ComfyUI execution failed"
	}
	return joined
}

func messageText(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case map[string]any:
		if text, ok := typed["message"].(string); ok {
			return text
		}
		encoded, err := json.Marshal(typed)
		if err != nil {
			return ""
		}
		return string(encoded)
	}
	return ""
}

// executionFailure wraps a ComfyUI execution error, adding the SageAttention hint
// when that is the actual cause. The raw ComfyUI text is unhelpful on its own.
func executionFailure(failure string) error {
	hint := ""
	if strings.Contains(failure, "sageattention is not new enough") ||
		strings.Contains(failure, "cannot apply MiniMax H3 Memory Efficient Sage Attention Patch") {
		hint = ". H3 needs SageAttention: run `pip install sageattention` in the ComfyUI Python environment (see docs/runtime-deps.md), restart ComfyUI, then retry."
	}
	return &httpx.Error{
		Status:  http.StatusBadGateway,
		Code:    "comfy_execution_failed",
		Message: "ComfyUI execution failed：" + util.Truncate(failure, 1200) + hint,
		Details: failure,
	}
}

// collectOutputFiles flattens a history record's outputs, de-duplicated.
func collectOutputFiles(history map[string]any, includePreview bool) []collectedFile {
	outputs, _ := history["outputs"].(map[string]any)
	var files []collectedFile
	seen := map[string]bool{}
	for nodeID, raw := range outputs {
		output, _ := raw.(map[string]any)
		for _, key := range []string{"images", "gifs", "videos", "audio"} {
			items, _ := output[key].([]any)
			for _, item := range items {
				entry, ok := item.(map[string]any)
				if !ok {
					continue
				}
				filename, _ := entry["filename"].(string)
				if filename == "" {
					continue
				}
				kind, _ := entry["type"].(string)
				if kind != "" && kind != "output" && !(includePreview && kind == "temp") {
					continue
				}
				subfolder, _ := entry["subfolder"].(string)
				dedupe := fmt.Sprintf("%s:%s:%s", defaultKind(kind), subfolder, filename)
				if seen[dedupe] {
					continue
				}
				seen[dedupe] = true
				files = append(files, collectedFile{
					Filename:  filename,
					Subfolder: subfolder,
					Type:      defaultKind(kind),
					NodeID:    nodeID,
				})
			}
		}
	}
	return files
}

func defaultKind(kind string) string {
	if kind == "" {
		return "output"
	}
	return kind
}

func (r *Runner) emit(callback func(ProgressEvent), event ProgressEvent) {
	if callback != nil {
		callback(event)
	}
}

func cancelled() error {
	return &httpx.Error{Status: http.StatusBadRequest, Code: "cancelled", Message: "generation cancelled"}
}
