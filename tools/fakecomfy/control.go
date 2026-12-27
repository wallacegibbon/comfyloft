package main

// The fake's own control surface, under /_fake.
//
// The prefix is deliberate and load-bearing: none of it exists in ComfyUI, so nothing comfyloft
// sends can reach it by accident, and a person can tell at a glance which routes are the pretence
// and which are the protocol. Everything here is reachable with curl, which is the point — the two
// things a test server has to be able to do that a Go test double cannot are change its behaviour
// without a restart and say what it has been doing.

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// routeControl registers the /_fake routes.
func (f *fake) routeControl(mux *http.ServeMux) {
	mux.HandleFunc("GET /_fake/state", f.handleFakeState)
	mux.HandleFunc("POST /_fake/fail", f.handleFakeFail)
	mux.HandleFunc("POST /_fake/reset", f.handleFakeReset)
}

// handleFakeState answers what the fake is: its configuration, its jobs and the classes it has seen
// that its own catalogue does not list.
func (f *fake) handleFakeState(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, f.snapshot())
}

// handleFakeFail arms the next failure. `where` picks which side of the run it lands on:
// "submit" rejects the POST with node_errors, "execution" lets the render start and then fail.
// Both are paths the server has to survive, and neither is otherwise reachable without a restart.
func (f *fake) handleFakeFail(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	var decoded struct {
		Where   string `json:"where"`
		Count   int    `json:"count"`
		Message string `json:"message"`
	}
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &decoded); err != nil {
			writeError(w, http.StatusBadRequest, "the body is not JSON: "+err.Error())
			return
		}
	}
	if decoded.Count <= 0 {
		decoded.Count = 1
	}
	if decoded.Message == "" {
		decoded.Message = f.opts.FailMessage
	}

	f.setFailMessage(decoded.Message)

	switch strings.ToLower(strings.TrimSpace(decoded.Where)) {
	case "", "submit":
		f.mu.Lock()
		f.failSubmissions += decoded.Count
		left := f.failSubmissions
		f.mu.Unlock()
		f.log("next %d submission(s) will be rejected: %s", decoded.Count, decoded.Message)
		writeJSON(w, map[string]any{"where": "submit", "queued": left})
	case "execution", "run", "render":
		f.mu.Lock()
		f.failExecutions += decoded.Count
		left := f.failExecutions
		f.mu.Unlock()
		f.log("next %d execution(s) will fail: %s", decoded.Count, decoded.Message)
		writeJSON(w, map[string]any{"where": "execution", "queued": left})
	default:
		writeError(w, http.StatusBadRequest, `"where" must be "submit" or "execution"`)
	}
}

// handleFakeReset drops every job and upload.
func (f *fake) handleFakeReset(w http.ResponseWriter, _ *http.Request) {
	f.reset()
	f.log("reset")
	writeJSON(w, map[string]any{"reset": true})
}

// handleWebSocket serves /ws.
//
// The hub opens one socket per client id and keeps it for the life of the run, so this handler owns
// the connection until the client goes away: register it, read whatever the client sends (the
// feature_flags message and, eventually, the close), and drop it when the read ends.
func (f *fake) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := upgrade(w, r)
	if err != nil {
		f.log("websocket handshake failed: %v", err)
		return
	}

	clientID := r.URL.Query().Get("clientId")
	if clientID == "" {
		// ComfyUI accepts both spellings; the hub sends `clientId`. Without one there is nothing to
		// key the socket by, so it is answered and closed rather than left to fail later.
		writeJSON(w, map[string]any{"type": "fakecomfy", "data": map[string]any{"error": "no clientId"}})
		conn.close()
		return
	}

	f.mu.Lock()
	f.sockets[clientID] = conn
	f.mu.Unlock()
	f.log("websocket opened for client %s", clientID)

	// Tell the client the preview metadata it asked for is supported, which is what the real server
	// answers the feature_flags message with.
	_ = conn.writeText([]byte(`{"type":"feature_flags","data":{"supports_preview_metadata":true}}`))

	for {
		message, err := conn.readMessage()
		if err != nil {
			break
		}
		f.handleClientMessage(clientID, message)
	}

	f.forgetSocket(conn)
	conn.close()
	f.log("websocket closed for client %s", clientID)
}

// handleClientMessage looks at what the client sent. The only message the hub sends is the
// feature_flags request, and answering it is what lets preview frames carry step metadata.
func (f *fake) handleClientMessage(clientID string, message []byte) {
	var decoded struct {
		Type string `json:"type"`
		Data struct {
			SupportsPreviewMetadata *bool `json:"supports_preview_metadata"`
		} `json:"data"`
	}
	if err := json.Unmarshal(message, &decoded); err != nil {
		return
	}
	f.log("client %s sent %q", clientID, decoded.Type)
}
