package main

// The gate on the fake itself: it is driven by the same client the server uses, so anything it gets
// wrong about the protocol fails here rather than confusing someone who pointed a real server at it.
//
// That is the reason this test exists rather than a set of curl checks. `internal/comfy` is the only
// consumer that matters, and it is a hand-written HTTP and WebSocket client with its own expectations
// about shapes (`prompt_id`, the unwrapped history entry, bare base64 previews). A fake that answered
// plausibly-but-differently would pass a smoke test and still break the server it stands in for, so
// driving it through `comfy.Client` and `comfy.DialWS` makes the fake's contract the client's.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"image/png"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"comfyloft/internal/comfy"
	"comfyloft/internal/logx"
	"comfyloft/internal/workflow"
)

// testGraph is a small API-format graph with one sampler and one SaveImage, so the step plan is known
// and the artifact kind is unambiguous.
const testGraph = `{
  "1": {"class_type": "UNETLoader", "inputs": {"unet_name": "test_model.safetensors"}},
  "4": {"class_type": "KSampler", "inputs": {"steps": 6, "seed": 1, "cfg": 1}},
  "9": {"class_type": "SaveImage", "inputs": {"filename_prefix": "fixture", "images": ["4", 0]}}
}`

// harness is a running fake and the address it answers on.
type harness struct {
	instance *fake
	url      string
}

// startFake boots the fake on a random port with a workflows directory holding the fixture graph.
// `mutate` adjusts the options, for the cases a test needs a different fake.
func startFake(t *testing.T, mutate func(*options)) harness {
	t.Helper()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "fixture.json"), []byte(testGraph), 0o644); err != nil {
		t.Fatalf("write the fixture graph: %v", err)
	}
	catalogue, warnings, err := buildCatalogue(dir)
	if err != nil {
		t.Fatalf("buildCatalogue: %v", err)
	}
	if len(warnings) > 0 {
		t.Fatalf("the fixture graph was not readable: %v", warnings)
	}

	opts := &options{
		WorkflowsDir: dir,
		Duration:     240 * time.Millisecond,
		Preview:      true,
		GPUName:      "cuda:0 fixture",
	}
	if mutate != nil {
		mutate(opts)
	}

	instance := newFake(opts, catalogue, warnings, t.TempDir())
	server := httptest.NewServer(instance.handler())
	t.Cleanup(server.Close)
	return harness{instance: instance, url: server.URL}
}

// client builds the real ComfyUI client against the fake, which is the whole point of the harness.
func (h harness) client(t *testing.T) *comfy.Client {
	t.Helper()
	client, err := comfy.New(comfy.Options{
		BaseURL:   h.url,
		TimeoutMs: 10_000,
		Logger:    logx.NewWithWriter("fakecomfy-test", io.Discard),
	})
	if err != nil {
		t.Fatalf("comfy.New: %v", err)
	}
	return client
}

// TestTheFakeAnswersTheProbesTheServerMakes covers the three calls a server makes before it will
// believe anything is there: the reachability probe, the node scan and the folder mapping.
func TestTheFakeAnswersTheProbesTheServerMakes(t *testing.T) {
	running := startFake(t, nil)
	client := running.client(t)
	ctx := context.Background()

	if !client.IsReachable(ctx) {
		t.Fatal("the fake is not reachable through /system_stats")
	}

	stats, err := client.SystemStats(ctx)
	if err != nil {
		t.Fatalf("SystemStats: %v", err)
	}
	if devices, _ := stats["devices"].([]any); len(devices) == 0 {
		t.Fatal("no device reported, so the panel would show no GPU at all")
	}

	objectInfo, err := client.ObjectInfo(ctx)
	if err != nil {
		t.Fatalf("ObjectInfo: %v", err)
	}
	// The catalogue is derived from the workflows directory, so a class a graph uses has to be in it:
	// that is what makes the availability scan report the workflow as installed rather than greyed
	// out for a missing node.
	for _, class := range []string{"UNETLoader", "KSampler", "SaveImage"} {
		if _, ok := objectInfo[class]; !ok {
			t.Errorf("object_info is missing %s, which the fixture graph uses", class)
		}
	}
	node, _ := objectInfo["UNETLoader"].(map[string]any)
	input, _ := node["input"].(map[string]any)
	required, _ := input["required"].(map[string]any)
	definition, _ := required["unet_name"].([]any)
	if len(definition) == 0 {
		t.Fatal("UNETLoader.unet_name offers no options, so every graph would report a missing model")
	}
	listed, _ := definition[0].([]any)
	if len(listed) == 0 || listed[0] != "test_model.safetensors" {
		t.Errorf("unet_name options = %v, want the file the graph names", listed)
	}

	if paths := client.FolderPaths(ctx); len(paths) == 0 {
		t.Error("folder_paths is empty, so the installer would have no root to work in")
	}
	if snapshot := running.instance.snapshot(); snapshot["classes"].(int) == 0 {
		t.Error("the catalogue is empty")
	}
}

// TestASubmittedRunCompletesAndProducesADecodableImage is the whole path a canvas run takes: submit,
// watch it progress over the socket, collect the artifact and decode what came back.
func TestASubmittedRunCompletesAndProducesADecodableImage(t *testing.T) {
	running := startFake(t, nil)
	client := running.client(t)
	ctx := context.Background()

	conn, err := comfy.DialWS(ctx, running.url+"/ws?clientId=fixture-client")
	if err != nil {
		t.Fatalf("DialWS: %v", err)
	}
	defer conn.Close()

	submitted, err := client.Submit(ctx, mustGraph(t), "fixture-client")
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}

	// Read until the run reports it is over. The hub binds the prompt to the socket straight after
	// submitting, so events may overtake that; what matters is that both kinds arrive.
	sawProgress, sawPreview := false, false
	deadline := time.Now().Add(10 * time.Second)
	for {
		if time.Now().After(deadline) {
			t.Fatal("the run never reported execution_success over the websocket")
		}
		message, err := conn.ReadMessage(ctx)
		if err != nil {
			t.Fatalf("reading the websocket: %v", err)
		}
		var event struct {
			Type string          `json:"type"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(message, &event); err != nil {
			t.Fatalf("decoding the event: %v", err)
		}

		switch event.Type {
		case "progress_state":
			var data struct {
				PromptID string         `json:"prompt_id"`
				Nodes    map[string]any `json:"nodes"`
			}
			if err := json.Unmarshal(event.Data, &data); err != nil {
				t.Fatalf("decoding progress_state: %v", err)
			}
			if data.PromptID != submitted.PromptID {
				t.Errorf("progress is for %q, want %q", data.PromptID, submitted.PromptID)
			}
			if len(data.Nodes) == 0 {
				t.Error("progress_state carries no nodes")
			}
			sawProgress = true

		case "kj_preview_override":
			var data struct {
				Image string `json:"image"`
				Mime  string `json:"mime"`
				Step  *int   `json:"step"`
				Total *int   `json:"total"`
			}
			if err := json.Unmarshal(event.Data, &data); err != nil {
				t.Fatalf("decoding the preview: %v", err)
			}
			// The server's preview route base64-decodes this and writes the bytes, so anything but an
			// encoded image would surface there as a corrupt-preview error.
			body, err := base64.StdEncoding.DecodeString(data.Image)
			if err != nil {
				t.Fatalf("the preview image is not base64: %v", err)
			}
			if _, err := png.Decode(bytes.NewReader(body)); err != nil {
				t.Errorf("the preview frame is not a PNG: %v", err)
			}
			sawPreview = true

		case "feature_flags":
			// The fake answering the client's feature request; not what this test is about.

		case "execution_success":
			if !sawProgress {
				t.Error("the run reported no progress over the websocket")
			}
			if !sawPreview {
				t.Error("the run reported no preview frame over the websocket")
			}
			collectArtifact(t, client, submitted.PromptID)
			return

		default:
			t.Errorf("unexpected event type %q", event.Type)
		}
	}
}

// TestAnInjectedExecutionFailureSurfacesAsAnError checks the path a failed render takes: the run stays
// unfinished until it fails, and the failure is reported in the shape the runner reads.
func TestAnInjectedExecutionFailureSurfacesAsAnError(t *testing.T) {
	running := startFake(t, func(opts *options) { opts.FailExecutions = 1 })
	client := running.client(t)
	ctx := context.Background()

	submitted, err := client.Submit(ctx, mustGraph(t), "fixture-client")
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	history := waitForHistory(t, client, submitted.PromptID)

	status, _ := history["status"].(map[string]any)
	if status["status_str"] != "error" {
		t.Fatalf("status = %v, want an error", status)
	}
	if messages, _ := status["messages"].([]any); len(messages) == 0 {
		t.Error("a failed run reported no messages")
	}
}

// TestAnInjectedSubmissionFailureIsANodeError checks the other failure: ComfyUI refusing the graph,
// which `Submit` turns into a 400 rather than a run that never starts.
func TestAnInjectedSubmissionFailureIsANodeError(t *testing.T) {
	running := startFake(t, func(opts *options) { opts.FailSubmissions = 1 })
	client := running.client(t)

	_, err := client.Submit(context.Background(), mustGraph(t), "fixture-client")
	if err == nil {
		t.Fatal("expected the submission to be rejected")
	}
	comfyErr, ok := err.(*comfy.Error)
	if !ok {
		t.Fatalf("error type = %T, want *comfy.Error", err)
	}
	if comfyErr.Code != "node_errors" {
		t.Errorf("code = %q, want node_errors", comfyErr.Code)
	}
}

// TestAnUploadComesBackFromView covers the input side: a canvas upload is stored and readable again,
// which is how a reference image reaches a run.
func TestAnUploadComesBackFromView(t *testing.T) {
	running := startFake(t, nil)
	client := running.client(t)

	uploaded, err := client.UploadImage(context.Background(), []byte("pixels"), "reference.png", "image/png")
	if err != nil {
		t.Fatalf("UploadImage: %v", err)
	}
	if uploaded.Name != "reference.png" || uploaded.Type != "input" {
		t.Errorf("upload = %+v", uploaded)
	}
	viewed, err := client.View(context.Background(), uploaded.Name, uploaded.Subfolder, uploaded.Type)
	if err != nil {
		t.Fatalf("View: %v", err)
	}
	if string(viewed.Body) != "pixels" {
		t.Errorf("body = %q, want the uploaded bytes", viewed.Body)
	}
}

// TestInterruptStopsARender is the cancellation path: an interrupted job reports no history entry, so a
// cancelled run cannot come back as a finished one.
func TestInterruptStopsARender(t *testing.T) {
	running := startFake(t, func(opts *options) { opts.Duration = 30 * time.Second })
	client := running.client(t)
	ctx := context.Background()

	submitted, err := client.Submit(ctx, mustGraph(t), "fixture-client")
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	running.instance.mu.Lock()
	job, ok := running.instance.jobs[submitted.PromptID]
	running.instance.mu.Unlock()
	if !ok {
		t.Fatal("the submission was not recorded")
	}
	running.instance.interrupt(job)

	history, err := client.History(ctx, submitted.PromptID)
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if history != nil {
		t.Error("an interrupted run reported a history entry")
	}
}

// TestTheAudioArtifactIsARealWAV pins the bytes an audio run returns.
//
// This is a header-level check on purpose, and it exists because the first version of the fake wrote
// the RIFF fields big-endian: the file was still a RIFF file, still served as audio/wav, still
// downloaded fine, and only failed when a decoder read the format tag. A test that merely checked the
// content type or the byte count would have passed it.
func TestTheAudioArtifactIsARealWAV(t *testing.T) {
	body := renderWAV(1)

	if len(body) < 44 {
		t.Fatalf("the WAV is %d bytes, too short to have a header", len(body))
	}
	if got := string(body[0:4]); got != "RIFF" {
		t.Errorf("first chunk = %q, want RIFF", got)
	}
	if got := string(body[8:12]); got != "WAVE" {
		t.Errorf("form type = %q, want WAVE", got)
	}
	// Little-endian, because that is what RIFF says: read big-endian and this is a different number.
	if declared := binary.LittleEndian.Uint32(body[4:8]); int(declared) != len(body)-8 {
		t.Errorf("RIFF size = %d, want %d (the file is not little-endian, or the payload is miscounted)",
			declared, len(body)-8)
	}
	if got := string(body[12:16]); got != "fmt " {
		t.Errorf("first subchunk = %q, want \"fmt \"", got)
	}
	if tag := binary.LittleEndian.Uint16(body[20:22]); tag != 1 {
		t.Errorf("format tag = %d, want 1 (PCM)", tag)
	}
	if channels := binary.LittleEndian.Uint16(body[22:24]); channels != 1 {
		t.Errorf("channels = %d, want 1", channels)
	}
	if rate := binary.LittleEndian.Uint32(body[24:28]); rate != 8000 {
		t.Errorf("sample rate = %d, want 8000", rate)
	}
	if bits := binary.LittleEndian.Uint16(body[34:36]); bits != 16 {
		t.Errorf("bits per sample = %d, want 16", bits)
	}
	if got := string(body[36:40]); got != "data" {
		t.Errorf("second subchunk = %q, want \"data\"", got)
	}
	if declared := binary.LittleEndian.Uint32(body[40:44]); int(declared) != len(body)-44 {
		t.Errorf("data size = %d, want %d", declared, len(body)-44)
	}
}

// TestTheCatalogueIsReadOffTheGraphs pins the one behaviour the fake cannot afford to get wrong: a
// model file a graph names has to appear as installed, or the availability scan reports every
// workflow as missing a model and the model list is useless.
func TestTheCatalogueIsReadOffTheGraphs(t *testing.T) {
	dir := t.TempDir()
	graph := `{"1": {"class_type": "UNETLoader", "inputs": {"unet_name": "one.safetensors"}},
	           "2": {"class_type": "UNETLoader", "inputs": {"unet_name": "two.safetensors"}},
	           "3": {"class_type": "VAELoader", "inputs": {"vae_name": "none"}}}`
	if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(graph), 0o644); err != nil {
		t.Fatal(err)
	}
	catalogue, _, err := buildCatalogue(dir)
	if err != nil {
		t.Fatalf("buildCatalogue: %v", err)
	}

	listed := catalogue.models[modelKey("UNETLoader", "unet_name")]
	if len(listed) != 2 || listed[0] != "one.safetensors" || listed[1] != "two.safetensors" {
		t.Errorf("unet_name options = %v, want both files sorted", listed)
	}
	// "none" is ComfyUI's sentinel for a disabled input, not a file that exists.
	if options := catalogue.models[modelKey("VAELoader", "vae_name")]; len(options) != 0 {
		t.Errorf("vae_name options = %v, want none: \"none\" is a sentinel, not a model", options)
	}
}

func waitForHistory(t *testing.T, client *comfy.Client, promptID string) map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		history, err := client.History(context.Background(), promptID)
		if err != nil {
			t.Fatalf("History: %v", err)
		}
		if history != nil {
			return history
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("prompt %s never finished", promptID)
	return nil
}

// collectArtifact downloads a finished run's output and decodes it, which is the last step every
// successful run ends with.
func collectArtifact(t *testing.T, client *comfy.Client, promptID string) {
	t.Helper()
	history := waitForHistory(t, client, promptID)

	outputs, _ := history["outputs"].(map[string]any)
	node, _ := outputs["9"].(map[string]any)
	images, _ := node["images"].([]any)
	if len(images) == 0 {
		t.Fatalf("the finished run reported no image: %v", history["outputs"])
	}
	entry, _ := images[0].(map[string]any)
	if entry["filename"] != "fixture_00001.png" {
		t.Errorf("filename = %v, want the graph's own prefix and a counter", entry["filename"])
	}

	filename, _ := entry["filename"].(string)
	viewed, err := client.View(context.Background(), filename, "", "output")
	if err != nil {
		t.Fatalf("View: %v", err)
	}
	if viewed.ContentType != "image/png" {
		t.Errorf("content type = %q, want image/png", viewed.ContentType)
	}
	decoded, err := png.Decode(bytes.NewReader(viewed.Body))
	if err != nil {
		t.Fatalf("the output is not a decodable PNG: %v", err)
	}
	if decoded.Bounds().Dx() == 0 {
		t.Error("the output image is empty")
	}
}

func mustGraph(t *testing.T) workflow.Graph {
	t.Helper()
	var graph map[string]any
	if err := json.Unmarshal([]byte(testGraph), &graph); err != nil {
		t.Fatalf("decode the fixture graph: %v", err)
	}
	return workflow.Graph(graph)
}
