package main

// The ten routes `internal/comfy` calls, and nothing else.
//
// Every handler answers the shape the client decodes, not a shape that would merely be plausible:
// /prompt returns `prompt_id` or `node_errors` because `Submit` looks for exactly those; /history
// returns the entry unwrapped by prompt id because `History` indexes it that way; /upload/image
// answers `name` because a missing name is an error the client raises. A fake that got these
// loosely would pass its own smoke test and still break the server it is meant to stand in for.

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"comfyloft/internal/workflow"
)

// handler wires the routes. Go 1.22's method-aware patterns are used so a wrong method is a 405
// rather than a 404 that sends someone looking for the wrong problem.
func (f *fake) handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /system_stats", f.handleSystemStats)
	mux.HandleFunc("GET /object_info", f.handleObjectInfo)
	mux.HandleFunc("GET /internal/folder_paths", f.handleFolderPaths)

	mux.HandleFunc("POST /prompt", f.handleSubmit)
	mux.HandleFunc("GET /history/{promptID}", f.handleHistory)
	mux.HandleFunc("GET /view", f.handleView)
	mux.HandleFunc("POST /upload/image", f.handleUpload)
	mux.HandleFunc("POST /queue", f.handleQueue)
	mux.HandleFunc("POST /interrupt", f.handleInterrupt)
	mux.HandleFunc("POST /free", f.handleFree)

	mux.HandleFunc("GET /ws", f.handleWebSocket)

	f.routeControl(mux)

	return f.logging(mux)
}

// logging wraps the mux with the one line per request that makes a misbehaving client visible.
func (f *fake) logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.log("%s %s", r.Method, r.URL.RequestURI())
		next.ServeHTTP(w, r)
	})
}

func (f *fake) handleSystemStats(w http.ResponseWriter, _ *http.Request) {
	gib := int64(1024 * 1024 * 1024)
	total := int64(f.opts.VRAMTotal) * 1024 * 1024
	free := int64(f.opts.VRAMFreeMB) * 1024 * 1024
	if free > total {
		free = total
	}

	ramTotal := int64(32) * gib
	ramFree := int64(20) * gib
	if info, err := readMemInfo(); err == nil {
		ramTotal, ramFree = info.total, info.free
	}

	writeJSON(w, map[string]any{
		"system": map[string]any{
			"os":              runtime.GOOS,
			"python_version":  "3.12.0 (fakecomfy)",
			"embedded_python": false,
			"comfyui_version": "0.0.0-fakecomfy",
			"comfyui_folder":  f.root,
			"ram_total":       ramTotal,
			"ram_free":        ramFree,
		},
		"devices": []any{
			map[string]any{
				"name":             f.opts.GPUName,
				"index":            0,
				"vram_total":       total,
				"vram_free":        free,
				"torch_vram_total": total,
				"torch_vram_free":  free,
			},
		},
	})
}

func (f *fake) handleObjectInfo(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, f.catalogue.objectInfo())
}

func (f *fake) handleFolderPaths(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, f.catalogue.folderPaths(f.root))
}

// handleSubmit is POST /prompt. It answers either a prompt id or the node_errors a rejected graph
// gets, because those are the two things `Submit` distinguishes.
func (f *fake) handleSubmit(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "cannot read the request body")
		return
	}
	var decoded struct {
		Prompt   map[string]any `json:"prompt"`
		ClientID string         `json:"client_id"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		writeError(w, http.StatusBadRequest, "the body is not JSON: "+err.Error())
		return
	}
	if len(decoded.Prompt) == 0 {
		writeError(w, http.StatusBadRequest, "the request carries no prompt")
		return
	}

	f.mu.Lock()
	reject := f.failSubmissions > 0
	if reject {
		f.failSubmissions--
	}
	f.mu.Unlock()
	if reject {
		// The shape ComfyUI uses when validation fails, and the one `formatNodeErrors` flattens
		// into the message the run reports.
		writeJSON(w, map[string]any{
			"node_errors": map[string]any{
				"0": map[string]any{
					"errors": []any{map[string]any{
						"message":    f.opts.FailMessage,
						"details":    "",
						"extra_info": map[string]any{},
					}},
				},
			},
		})
		return
	}

	graph := workflow.Graph(decoded.Prompt)
	current := f.submit(graph, decoded.ClientID)
	f.log("prompt %s accepted: %d node(s), kind %s, %d planned step(s)",
		current.id, len(graph), current.kind, current.plan.Total)

	writeJSON(w, map[string]any{
		"prompt_id": current.id,
		"number":    current.number,
	})
}

func (f *fake) handleHistory(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("promptID")
	record := f.history(id)
	if record == nil {
		// An empty object, not a 404: a prompt that is still running is not an error, and this is
		// what makes the runner keep polling instead of giving up.
		writeJSON(w, map[string]any{})
		return
	}
	writeJSON(w, record)
}

// handleView serves one file. The type/subfolder/filename triple is how ComfyUI addresses an output
// and how `View` builds its query.
func (f *fake) handleView(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	filename := query.Get("filename")
	subfolder := query.Get("subfolder")
	kind := query.Get("type")
	if kind == "" {
		kind = "output"
	}
	if filename == "" {
		writeError(w, http.StatusBadRequest, "no filename")
		return
	}

	file := f.lookup(kind, subfolder, filename)
	if file == nil {
		writeError(w, http.StatusNotFound, "no such file: "+filename)
		return
	}
	contentType := file.Mime
	if contentType == "" {
		contentType = mime.TypeByExtension(path.Ext(filename))
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	_, _ = w.Write(file.Body)
}

// handleUpload stores one file and answers the name it was stored under.
func (f *fake) handleUpload(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(64 << 20); err != nil {
		writeError(w, http.StatusBadRequest, "cannot read the upload: "+err.Error())
		return
	}
	file, header, err := r.FormFile("image")
	if err != nil {
		writeError(w, http.StatusBadRequest, `the upload carries no "image" part`)
		return
	}
	defer file.Close()

	body, err := io.ReadAll(io.LimitReader(file, 64<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "cannot read the uploaded file")
		return
	}

	name := header.Filename
	if name == "" {
		name = "input.png"
	}
	subfolder := strings.TrimSpace(r.FormValue("subfolder"))
	kind := strings.TrimSpace(r.FormValue("type"))
	if kind == "" {
		kind = "input"
	}

	stored := &fakeFile{
		Filename:  filepath.Base(name),
		Subfolder: subfolder,
		Type:      kind,
		Body:      body,
		Mime:      header.Header.Get("Content-Type"),
	}
	if stored.Mime == "" {
		stored.Mime = mime.TypeByExtension(path.Ext(stored.Filename))
	}
	f.store(stored)
	f.log("stored upload %s (%d bytes) as %s/%s", stored.Filename, len(body), kind, subfolder)

	writeJSON(w, map[string]any{
		"name":      stored.Filename,
		"subfolder": subfolder,
		"type":      kind,
	})
}

// handleQueue deletes queued items. `Cancel` posts a delete and then an interrupt, so a delete that
// arrives for a job still queued is what stops it before it ever renders.
func (f *fake) handleQueue(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	var decoded struct {
		Delete []string `json:"delete"`
	}
	if err := json.Unmarshal(body, &decoded); err == nil {
		for _, id := range decoded.Delete {
			f.mu.Lock()
			current, ok := f.jobs[id]
			f.mu.Unlock()
			if ok {
				f.interrupt(current)
			}
		}
	}
	writeJSON(w, map[string]any{})
}

func (f *fake) handleInterrupt(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	var decoded struct {
		PromptID string `json:"prompt_id"`
	}
	if err := json.Unmarshal(body, &decoded); err == nil && decoded.PromptID != "" {
		f.mu.Lock()
		current, ok := f.jobs[decoded.PromptID]
		f.mu.Unlock()
		if ok {
			f.interrupt(current)
		}
	}
	writeJSON(w, map[string]any{})
}

// handleFree answers the VRAM release. The fake has no memory to release, so it says so in the
// numbers rather than pretending: the panel's before/after reading is what gets checked.
func (f *fake) handleFree(w http.ResponseWriter, _ *http.Request) {
	f.log("free memory requested (nothing to unload)")
	writeJSON(w, map[string]any{})
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	// The `error` object is the shape `extractError` digs a message out of.
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": message}})
}

// memReading is a snapshot of the host's memory, used so the fake's /system_stats is plausible
// rather than a round number.
type memReading struct {
	total int64
	free  int64
}

// readMemInfo reads MemTotal and MemAvailable from /proc/meminfo.
//
// It is best-effort by design: anything unreadable leaves the caller's default in place, because a
// fake that refuses to start on a machine without /proc would be a worse test server than one that
// reports 32 GiB it does not have.
func readMemInfo() (memReading, error) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return memReading{}, err
	}
	var reading memReading
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		value, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		kib := value * 1024
		switch fields[0] {
		case "MemTotal:":
			reading.total = kib
		case "MemAvailable:":
			reading.free = kib
		}
	}
	if reading.total <= 0 {
		return memReading{}, fmt.Errorf("no MemTotal")
	}
	return reading, nil
}
