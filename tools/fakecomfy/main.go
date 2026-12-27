// Command fakecomfy is a ComfyUI stand-in: a server that speaks the part of ComfyUI's
// protocol this repository actually calls, without a GPU, a Python environment or a
// single model on disk.
//
// **Why it exists.** Everything downstream of `internal/comfy` — the run queue, the
// progress hub, the canvas, the MCP bridge — can only be exercised end to end against a
// real ComfyUI, which means a machine with the models installed. That makes the interesting
// half of the server untestable on a laptop, in CI, or while a render is occupying the one
// GPU there is. The unit suite already covers this ground with `httptest` handlers written
// per test, but those live in `_test.go` files: they cannot be pointed at by a running
// server, they answer one scenario each, and adding a scenario means adding Go.
//
// So this is the same idea moved out of the test files and given a listening socket: run it,
// point `COMFY_URL` at it, and the real `comfyloft-server` — with its real workflows, its real
// registry and its real scanner — runs against something that pretends to render.
//
// What it is *not*: it does not render. The images it returns are generated PNGs, the audio is
// a synthesised WAV, and a video is a placeholder unless `-video-file` names a real clip
// (see media.go). It is a protocol and pipeline test double, not a simulator of diffusion.
//
// Usage:
//
//	go run ./tools/fakecomfy                       # listen on 127.0.0.1:8188
//	COMFY_URL=http://127.0.0.1:8188 make run       # then start the server against it
//
// The surface it answers is exactly the ten routes and the one socket `internal/comfy` uses —
// /prompt, /history/{id}, /view, /upload/image, /queue, /interrupt, /free, /object_info,
// /system_stats, /internal/folder_paths and /ws. Anything else is a 404, which is the honest
// answer: if a future caller needs another route, the fake should grow it deliberately rather
// than answer everything with 200 and let a wrong assumption pass.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

// options is everything the command line can set. The fields the control API may change at
// runtime are the ones a person would want to turn while the server is already running
// (how long a render takes, what it produces, whether the next one fails); the rest describe
// the machine it pretends to be and are fixed at start.
type options struct {
	Addr         string
	WorkflowsDir string
	RootDir      string

	// Duration is how long one simulated render takes. Steps are spread across it, so a
	// graph with more sampler steps ticks faster rather than taking longer.
	Duration time.Duration
	// Output overrides what a run produces: "", image, video or audio. Empty means the
	// fake reads the graph's own save node, which is what makes one fake serve the image,
	// video and audio workflows without being told which is which.
	Output string
	// Preview sends kj_preview_override frames alongside the progress events.
	Preview bool

	GPUName    string
	VRAMTotal  int
	VRAMFreeMB int

	// Replacement media: when set, the fake serves these bytes instead of generating them,
	// so a run can be checked against a file a real player opens.
	ImageFile string
	VideoFile string
	AudioFile string

	// Failure budgets, decremented per submission. Both are also settable through
	// POST /_fake/fail, which is the useful one: it needs no restart.
	FailSubmissions int
	FailExecutions  int
	FailMessage     string

	Verbose bool
}

func main() {
	opts := parseFlags()

	root, temporary, err := prepareRoot(opts.RootDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fakecomfy: %v\n", err)
		os.Exit(1)
	}

	catalogue, warnings, err := buildCatalogue(opts.WorkflowsDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fakecomfy: %v\n", err)
		os.Exit(1)
	}

	fake := newFake(opts, catalogue, warnings, root)

	server := &http.Server{
		Addr:    opts.Addr,
		Handler: fake.handler(),
		// No read/write timeouts: a run is polled for minutes and the preview socket is
		// open for the life of the client, so a deadline would cut off exactly the traffic
		// this program exists to serve.
		ReadTimeout:  0,
		WriteTimeout: 0,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errs := make(chan error, 1)
	go func() {
		errs <- server.ListenAndServe()
	}()

	fake.announce()

	select {
	case err := <-errs:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "fakecomfy: %v\n", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}

	// Only the directory this process made is removed. A `-root` that was named belongs to whoever
	// named it, and a fake that deleted the operator's ComfyUI folder on exit would be the worst
	// possible thing for a program whose whole purpose is to stand in for one.
	if temporary {
		_ = os.RemoveAll(root)
	}
}

func parseFlags() *options {
	opts := &options{}
	flag.StringVar(&opts.Addr, "addr", "127.0.0.1:8188", "address to listen on")
	flag.StringVar(&opts.WorkflowsDir, "workflows", "workflows", "directory of graphs the node catalogue is read from")
	flag.StringVar(&opts.RootDir, "root", "", "fake ComfyUI root (input/, output/, models/); defaults to a temporary directory")
	flag.DurationVar(&opts.Duration, "duration", 2500*time.Millisecond, "how long one simulated render takes")
	flag.StringVar(&opts.Output, "output", "", "force the output kind: image, video or audio (default: read it off the graph)")
	flag.BoolVar(&opts.Preview, "preview", true, "send preview frames over /ws")

	flag.StringVar(&opts.GPUName, "gpu", "cuda:0 fakecomfy (no GPU)", "device name /system_stats reports")
	flag.IntVar(&opts.VRAMTotal, "vram-total", 16*1024, "device memory total, in MiB")
	flag.IntVar(&opts.VRAMFreeMB, "vram-free", 12*1024, "device memory free, in MiB")

	flag.StringVar(&opts.ImageFile, "image-file", "", "serve this file's bytes for image outputs instead of a generated PNG")
	flag.StringVar(&opts.VideoFile, "video-file", "", "serve this file's bytes for video outputs instead of a placeholder")
	flag.StringVar(&opts.AudioFile, "audio-file", "", "serve this file's bytes for audio outputs instead of a synthesised WAV")

	flag.IntVar(&opts.FailSubmissions, "fail-submissions", 0, "reject the first N POST /prompt calls with node_errors")
	flag.IntVar(&opts.FailExecutions, "fail-executions", 0, "make the first N renders fail during execution")
	flag.StringVar(&opts.FailMessage, "fail-message", "fakecomfy: injected failure", "message the injected failure carries")

	flag.BoolVar(&opts.Verbose, "verbose", false, "log every request")
	flag.Parse()
	return opts
}

// prepareRoot creates the directory tree the fake claims to be a ComfyUI installation.
//
// It is deliberately a temporary directory unless asked otherwise: comfyloft reads
// /internal/folder_paths to work out where it may install models, and pointing that at a real
// ComfyUI install from a test server would be how a test run ends up writing into someone's
// model folder. The second return value says whether this process made the directory, which is what
// the shutdown path needs in order to clean up after itself and nothing else.
func prepareRoot(dir string) (string, bool, error) {
	temporary := false
	if dir == "" {
		temporary = true
		dir = filepath.Join(os.TempDir(), fmt.Sprintf("fakecomfy-%d", os.Getpid()))
	}
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return "", false, err
	}
	for _, sub := range []string{
		"input", "output", "custom_nodes", "user",
		"models/checkpoints", "models/diffusion_models", "models/text_encoders", "models/vae",
		"models/loras", "models/upscale_models", "models/latent_upscale_models",
		"models/vae_approx", "models/vdn", "models/clip_vision",
	} {
		if err := os.MkdirAll(filepath.Join(absolute, sub), 0o755); err != nil {
			return "", temporary, err
		}
	}
	return absolute, temporary, nil
}
