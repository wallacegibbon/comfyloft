package server

// The MCP endpoint, through the HTTP layer: what AlayaCore sees when it reads the `mcp.conf` this
// server wrote for it.
//
// These tests are about the two halves that have to agree: a call arrives carrying only a session name in
// a header — put there by the bridge from the environment its parent inherited — so that name has to be
// enough to find the session that sent it; and the tool names the model sees are not the names that
// arrive here.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"comfyloft/internal/config"
	"comfyloft/internal/mcpstdio"
)

// startMCPServer is a server whose agent is the fake binary and whose operator configuration has one
// file in it, so a session's copy can be recognised.
func startMCPServer(t *testing.T) (*httptest.Server, *Server, string) {
	t.Helper()
	dir := t.TempDir()
	binary := filepath.Join(dir, "fake-agent")
	if err := os.WriteFile(binary, []byte(fakeAgentScript), 0o755); err != nil {
		t.Fatalf("write fake agent: %v", err)
	}
	configDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(configDir, "model.conf"), []byte("the operator's models\n"), 0o644); err != nil {
		t.Fatalf("write model.conf: %v", err)
	}
	t.Setenv("FAKE_SPAWN_LOG", filepath.Join(dir, "spawned"))
	t.Setenv("ALAYACORE_BIN", binary)
	t.Setenv("AGENT_CONFIG_PATH", configDir)

	srv := newTestServer(t, newFakeComfy(t), config.WithAgentConfigPath(configDir))
	server := httptest.NewServer(srv.Handler())
	t.Cleanup(server.Close)
	return server, srv, configDir
}

// postMCP sends one JSON-RPC call to the bridge endpoint and returns the status and the decoded answer.
//
// The endpoint is the loopback listener, not the main handler: a tool that creates nodes has no business
// on the address COMFYLOFT_SERVER_HOST names, and this is also what lets the tests check the two headers without
// going through a real bridge process.
func postMCP(t *testing.T, server *Server, session string, call map[string]any) (int, map[string]any, error) {
	t.Helper()
	body, err := json.Marshal(call)
	if err != nil {
		return 0, nil, err
	}
	request, err := http.NewRequest(http.MethodPost, server.mcpURL+"/mcp", bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	if session != "" {
		request.Header.Set("X-Comfyloft-Session", session)
	}
	request.Header.Set("X-Comfyloft-Bridge", mcpstdio.Version)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	var answer map[string]any
	if response.StatusCode == http.StatusOK {
		if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
			return response.StatusCode, nil, err
		}
	}
	return response.StatusCode, answer, nil
}

// mcpCall is postMCP for a call that is supposed to happen on this goroutine.
func mcpCall(t *testing.T, server *Server, session string, call map[string]any) (int, map[string]any) {
	t.Helper()
	status, answer, err := postMCP(t, server, session, call)
	if err != nil {
		t.Fatalf("mcp call: %v", err)
	}
	return status, answer
}

// toolCall is one `tools/call`, which is what an agent does once it has decided to use a tool.
func toolCall(id int, name string, arguments map[string]any) map[string]any {
	return map[string]any{
		"jsonrpc": "2.0", "id": id, "method": "tools/call",
		"params": map[string]any{"name": name, "arguments": arguments},
	}
}

// toolAnswerOf wraps content blocks the way the canvas sends them back.
func toolAnswerOf(callID string, content ...any) map[string]any {
	return map[string]any{"toolResult": map[string]any{"callId": callID, "content": content}}
}

// textBlock is one text content block, which is what most tools answer with.
func textBlock(text string) map[string]any {
	return map[string]any{"type": "text", "text": text}
}

// textOfResult is the one text block a tool result carries.
func textOfResult(t *testing.T, result map[string]any) string {
	t.Helper()
	content, ok := result["content"].([]any)
	if !ok || len(content) != 1 {
		t.Fatalf("result content = %v, want one block", result["content"])
	}
	return content[0].(map[string]any)["text"].(string)
}

// resultOf is the `result` of a call that has to succeed.
func resultOf(t *testing.T, answer map[string]any) map[string]any {
	t.Helper()
	if failure, ok := answer["error"]; ok {
		t.Fatalf("call failed: %v", failure)
	}
	result, ok := answer["result"].(map[string]any)
	if !ok {
		t.Fatalf("answer has no result: %v", answer)
	}
	return result
}

// TestMCPHandshakeIsEnoughToDiscoverTheTools: what AlayaCore does on connect — initialize, then
// tools/list — and what it has to get back for the server to show up at all.
func TestMCPHandshakeIsEnoughToDiscoverTheTools(t *testing.T) {
	_, server, _ := startMCPServer(t)

	_, answer := mcpCall(t, server, "whatever", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{},
	})
	handshake := resultOf(t, answer)
	if handshake["protocolVersion"] != mcpProtocolVersion {
		t.Fatalf("protocolVersion = %v, want %q", handshake["protocolVersion"], mcpProtocolVersion)
	}
	if _, ok := handshake["serverInfo"]; !ok {
		t.Fatalf("handshake has no serverInfo: %v", handshake)
	}

	_, answer = mcpCall(t, server, "whatever", map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/list",
	})
	tools, ok := resultOf(t, answer)["tools"].([]any)
	if !ok || len(tools) == 0 {
		t.Fatalf("tools/list = %v, want at least one tool", answer)
	}
	// The vocabulary, in the order it is offered: a name that disappears from here is a tool the canvas
	// can no longer be asked for.
	var names []string
	for _, tool := range tools {
		names = append(names, tool.(map[string]any)["name"].(string))
	}
	if strings.Join(names, ",") != "ping,list_nodes,create_node,connect,capture_frame,join_clips,set_prompt,set_text,set_node,generate,list_models,stop_node,read_node,read_prompt,read_text,read_media,delete_node,restore_node,focus_node,move_node,group_nodes,ungroup_nodes,resize_node" {
		t.Fatalf("tools/list = %v, want ping, list_nodes, create_node, connect, capture_frame, join_clips, set_prompt, set_text, set_node, generate, list_models, stop_node, read_node, read_prompt, read_text, read_media, delete_node, restore_node, focus_node, move_node, group_nodes, ungroup_nodes, resize_node", names)
	}
}

// TestCanvasRulesReachTheModelWhereItReadsThem: every rule the canvas teaches is checked in the place the
// model is given it. A rule about *choosing* between tools is served on `initialize`, because that is the
// text a client puts where its system prompt goes and the model has it before it reaches for anything; a
// rule about one tool is stated in that tool's description or argument schema, where the temptation to
// break it actually arrives (#369). Either way, one phrase per rule: a rule that loses its sentence is a
// behaviour that quietly goes back to being decided by the model's taste (#281, #282, #286).
//
// The last check is the channel, not the policy. AlayaCore appends `instructions` to its own prompt after
// cutting it at 4 KiB and marking the cut "… (truncated)" — so an over-long text is a set of rules that
// silently stops existing. Anything new that concerns one tool belongs in that tool's description.
func TestCanvasRulesReachTheModelWhereItReadsThem(t *testing.T) {
	_, server, _ := startMCPServer(t)

	_, answer := mcpCall(t, server, "whatever", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{},
	})
	instructions, ok := resultOf(t, answer)["instructions"].(string)
	if !ok || instructions == "" {
		t.Fatalf("initialize does not describe the canvas: %v", resultOf(t, answer))
	}

	_, answer = mcpCall(t, server, "whatever", map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	tools, ok := resultOf(t, answer)["tools"].([]any)
	if !ok || len(tools) == 0 {
		t.Fatalf("tools/list = %v, want at least one tool", answer)
	}
	// What the model is handed about one tool: its description and its argument descriptions. The schema is
	// re-encoded without HTML escaping so the text is compared as it was written.
	seen := map[string]string{"instructions": instructions}
	for _, entry := range tools {
		tool := entry.(map[string]any)
		var schema bytes.Buffer
		encoder := json.NewEncoder(&schema)
		encoder.SetEscapeHTML(false)
		if err := encoder.Encode(tool["inputSchema"]); err != nil {
			t.Fatalf("inputSchema of %v: %v", tool["name"], err)
		}
		seen[tool["name"].(string)] = tool["description"].(string) + "\n" + schema.String()
	}

	rules := []struct{ where, phrase string }{
		// The rules between tools: which to reach for, and what a turn looks like.
		{"instructions", "Your tools are the canvas_* tools"},
		{"instructions", "Prefer a connection to a copy"},
		{"instructions", "copy content only when the user asked for a separate copy"},
		// #203: said once, in the box or in the card.
		{"instructions", "leave that node's own prompt empty"},
		{"instructions", "only that node needs them"},
		{"instructions", "A wire carries what a node holds"},
		{"instructions", "carries nothing"},
		// #286: candidates are one card the pictures share, pressed one by one.
		{"instructions", "several pictures of the same thing to choose from"},
		{"instructions", "leave their own prompts empty"},
		{"instructions", "press each one with canvas_generate"},
		{"instructions", "press only after the canvas has answered your connections"},
		{"instructions", "another candidate is a new node"},
		// #286: layout is checked against the sizes, not guessed.
		{"instructions", "read the card sizes list_nodes reports"},
		{"instructions", "not on top of each other"},
		// #290: a group is structure the user owns.
		{"instructions", "Grouping is the user's tidying"},
		// #286: asking about a node is answered by moving the user's view to it, and named in plain text —
		// the panel draws Markdown and no HTML, so a tag reaches the user as its own text.
		{"instructions", "name it with an @ in front"},
		{"instructions", "the id the tools answer with"},
		{"instructions", "not dressed in a tag"},
		{"instructions", "the panel draws no HTML"},
		{"instructions", "Naming a node is not showing it"},
		{"instructions", "the viewport is the user's"},
		// #323/#324: a longer clip is a chain of clips, and one frame at a time.
		{"instructions", "canvas_capture_frame"},
		{"instructions", "the next clip's first frame"},
		{"instructions", "canvas_join_clips"},
		{"instructions", "in the order you name"},
		// #326: a run reports back on its own, so waiting for it or polling it is the wrong thing to do with
		// a turn. It was in `generate`'s description and answer, which is where a rule about working goes to
		// be forgotten: the temptation arrives after the call, when the description has been read and gone.
		{"instructions", "Pressing is not waiting"},
		{"instructions", "finished, failed or cancelled"},
		{"instructions", "Do not wait for it and do not poll the node"},
		// #310: a run the agent started can be ended, and that is what makes pressing safe.
		{"instructions", "canvas_stop_node"},
		{"instructions", "Press nothing you cannot stop"},
		// #327: a delete is a move into the canvas's trash, so it is neither permanent nor something to avoid.
		{"instructions", "Deleting is a move, not a loss"},
		{"instructions", "canvas_restore_node"},
		{"instructions", "a mistake of yours is one call away from being undone"},

		// The rules about one tool, in that tool's own words.
		// #290: membership is a line list_nodes states, never where the cards stand.
		{"list_nodes", "positions never answer that question"},
		// The mechanism, not just the policy: `connect` says what a text connection does, because that is
		// the fact the agent got wrong — it took the connection as a reason the box did not matter — and it
		// carries one worked example of each order, because the table used to describe only one direction and
		// text into a picture is the wiring #203 asks for (#206).
		{"connect", "say them twice"},
		{"connect", "fromNodeId is the text node"},
		{"connect", "a picture into a text node"},
		// #203 again, at the tool that would overwrite someone else's words.
		{"set_prompt", "before rewriting one you did not write"},
		// A text node is its words and nothing else; a picture is a prompt. The two shapes are stated by the
		// four tools that could get them wrong.
		{"set_text", "the only way to change a text node"},
		{"read_text", "it has no prompt, and nothing generates it"},
		{"read_prompt", "A text node has no prompt at all"},
		{"generate", "A text node generates nothing"},
		// The one read that costs real context has a name of its own, so the cheap ones stay cheap.
		{"read_media", "the one read that costs real context"},
		// The shape of a run and which run it is are one call, and it is read back before it is changed.
		{"set_node", "Read the node with read_node before you set it"},
		// The model is still the one change that alters what the picture is, and that rule is said in words
		// rather than carried by a tool of its own.
		{"set_node", "never to make a prompt fit, and never while tidying"},
		// #312: the model list is data, and the tool says to ask it.
		{"list_models", "Ask this before answering any question about models"},
		// #290: a group is structure, and a member is taken out by moving it.
		{"group_nodes", "A group is structure, not content"},
		{"ungroup_nodes", "move it out of the box with move_node"},
	}
	for _, rule := range rules {
		where, ok := seen[rule.where]
		if !ok {
			t.Fatalf("nothing is said about the tool %q", rule.where)
		}
		if !strings.Contains(where, rule.phrase) {
			t.Errorf("%s does not say %q", rule.where, rule.phrase)
		}
	}

	// `maxInstrBytes` in AlayaCore's internal/mcp/initializer.go.
	if len(instructions) > 4<<10 {
		t.Errorf("initialize's instructions are %d bytes; the client cuts them at %d and the tail of the rules never reaches the model", len(instructions), 4<<10)
	}
}

// TestMCPToolIsRunByTheCanvas is the whole point of the pipe: a call carries no identity, the URL has to
// be enough to find the session, and only the page can actually run the tool.
func TestMCPToolIsRunByTheCanvas(t *testing.T) {
	server, api, _ := startMCPServer(t)
	session := canvasSession(t, server)
	conn := openSocket(t, server, session)

	answered := make(chan map[string]any, 1)
	go func() {
		_, answer, err := postMCP(t, api, session, toolCall(3, "ping", map[string]any{"where": "here"}))
		if err != nil {
			answered <- map[string]any{"post": err.Error()}
			return
		}
		answered <- answer
	}()

	// The page is asked, with an id to answer with and the arguments as they were sent.
	asked := nextEvent(t, conn)
	if asked["type"] != "tool" || asked["name"] != "ping" {
		t.Fatalf("canvas was asked %v, want a ping tool call", asked)
	}
	callID, ok := asked["callId"].(string)
	if !ok || callID == "" {
		t.Fatalf("tool call has no id: %v", asked)
	}
	if arguments, ok := asked["arguments"].(map[string]any); !ok || arguments["where"] != "here" {
		t.Fatalf("arguments = %v, want the call's own", asked["arguments"])
	}

	send(t, conn, toolAnswerOf(callID, textBlock("pong from the page")))

	answer := <-answered
	if failure, ok := answer["post"]; ok {
		t.Fatalf("post: %v", failure)
	}
	result := resultOf(t, answer)
	if text := textOfResult(t, result); text != "pong from the page" {
		t.Fatalf("tool result = %q, want what the canvas said", text)
	}
	if result["isError"] != nil {
		t.Fatalf("the call is an error: %v", result)
	}
}

// TestMCPCarriesTheBlocksThePageProduced is what a read tool needs: the content the canvas sends reaches
// AlayaCore unchanged. Nothing here inspects it, so a media block — and any field a later revision adds to
// one — has to survive the trip exactly as written.
func TestMCPCarriesTheBlocksThePageProduced(t *testing.T) {
	server, api, _ := startMCPServer(t)
	session := canvasSession(t, server)
	conn := openSocket(t, server, session)

	answered := make(chan map[string]any, 1)
	go func() {
		_, answer, err := postMCP(t, api, session, toolCall(8, "read_node", map[string]any{"nodeId": "image-1"}))
		if err != nil {
			answered <- map[string]any{"post": err.Error()}
			return
		}
		answered <- answer
	}()

	asked := nextEvent(t, conn)
	// A picture and a sentence, as the page would send a node's picture with its prompt.
	blocks := []any{
		textBlock("a red ceramic teapot"),
		map[string]any{"type": "image", "data": "iVBORw0KGgoAAAANSUhEUg==", "mimeType": "image/png"},
		map[string]any{"type": "resource", "resource": map[string]any{"uri": "canvas://video-1", "mimeType": "video/mp4", "blob": "AAAAIGZ0eXBpc29t"}},
	}
	send(t, conn, toolAnswerOf(asked["callId"].(string), blocks...))

	result := resultOf(t, <-answered)
	got, err := json.Marshal(result["content"])
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	want, err := json.Marshal(blocks)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("content = %s, want it carried through as %s", got, want)
	}
}

// TestMCPToolReportsWhatTheCanvasCalledAFailure: a tool that failed is a result the agent can read, not a
// broken response.
func TestMCPToolReportsWhatTheCanvasCalledAFailure(t *testing.T) {
	server, api, _ := startMCPServer(t)
	session := canvasSession(t, server)
	conn := openSocket(t, server, session)

	answered := make(chan map[string]any, 1)
	go func() {
		_, answer, err := postMCP(t, api, session, toolCall(4, "ping", map[string]any{}))
		if err != nil {
			answered <- map[string]any{"post": err.Error()}
			return
		}
		answered <- answer
	}()

	asked := nextEvent(t, conn)
	send(t, conn, map[string]any{"toolResult": map[string]any{
		"callId": asked["callId"], "content": []any{textBlock("there is no such node")}, "isError": true,
	}})

	result := resultOf(t, <-answered)
	if result["isError"] != true {
		t.Fatalf("a tool the canvas failed is not reported as one: %v", result)
	}
	if text := textOfResult(t, result); text != "there is no such node" {
		t.Fatalf("tool result = %q, want the canvas's reason", text)
	}
}

// TestMCPToolSaysWhenNoCanvasIsWatching: the agent outlives the page, so a tool call it makes while nobody
// is looking has nobody to run it — and has to be answered anyway, in words the agent can act on. It is not
// the end of the session: the next page runs the next call.
func TestMCPToolSaysWhenNoCanvasIsWatching(t *testing.T) {
	server, api, _ := startMCPServer(t)
	session := canvasSession(t, server)
	conn := openSocket(t, server, session)
	_ = conn.Close()
	time.Sleep(300 * time.Millisecond) // long enough for the server to notice the socket is gone

	_, answer := mcpCall(t, api, session, toolCall(5, "ping", map[string]any{}))
	result := resultOf(t, answer)
	if result["isError"] != true {
		t.Fatalf("a call with no canvas behind it is not an error: %v", result)
	}
	if text := textOfResult(t, result); !strings.Contains(text, "no canvas is connected") {
		t.Fatalf("answer = %q, want it to say no canvas is watching", text)
	}
	if got := spawns(t, os.Getenv("FAKE_SPAWN_LOG")); got != 1 {
		t.Fatalf("spawned %d agents, want the one the session already had", got)
	}
}

// TestMCPUnknownToolIsRefused: the vocabulary is the server's, so a name it never advertised does not
// reach the canvas at all.
func TestMCPUnknownToolIsRefused(t *testing.T) {
	server, api, _ := startMCPServer(t)
	session := canvasSession(t, server)
	openSocket(t, server, session)

	_, answer := mcpCall(t, api, session, toolCall(6, "empty_the_canvas", map[string]any{}))
	result := resultOf(t, answer)
	if text := textOfResult(t, result); !strings.Contains(text, "no tool named") {
		t.Fatalf("answer = %q, want it to refuse the name", text)
	}
}

// TestMCPToolSaysWhenNoAgentOwnsTheSession: a call that arrives after the session was released is
// answered, not dropped — the agent is waiting for this write.
func TestMCPToolSaysWhenNoAgentOwnsTheSession(t *testing.T) {
	_, server, _ := startMCPServer(t)

	_, answer := mcpCall(t, server, "canvas-1", toolCall(7, "ping", map[string]any{}))
	result := resultOf(t, answer)
	if result["isError"] != true {
		t.Fatalf("a call with no agent behind it is not an error: %v", result)
	}
	if text := textOfResult(t, result); !strings.Contains(text, "no agent") {
		t.Fatalf("answer = %q, want it to say no agent is attached", text)
	}
}

// TestMCPNotificationIsAccepted: `notifications/initialized` has no id and no answer, and a server that
// replies to it leaves the client waiting for an answer to something it never asked.
func TestMCPNotificationIsAccepted(t *testing.T) {
	_, server, _ := startMCPServer(t)

	status, answer := mcpCall(t, server, "whatever", map[string]any{
		"jsonrpc": "2.0", "method": "notifications/initialized",
	})
	if status != http.StatusAccepted {
		t.Fatalf("notification answered %d, want %d", status, http.StatusAccepted)
	}
	if answer != nil {
		t.Fatalf("notification was answered with %v, want nothing", answer)
	}
}

// TestMCPOneStaticConfigServesEverySession is the point of moving the identity out of the URL: the file
// AlayaCore reads says nothing about a session, so two canvases can share it, and what tells them apart
// is the environment the server put in each spawned process.
func TestMCPOneStaticConfigServesEverySession(t *testing.T) {
	server, api, configDir := startMCPServer(t)
	envLog := filepath.Join(t.TempDir(), "environ")
	t.Setenv("FAKE_ENV_LOG", envLog)

	one := canvasSession(t, server)
	openSocket(t, server, one)
	first := waitForEnv(t, envLog)

	// The file the agent reads: written by the server, identical for everyone, naming the bridge.
	written, err := os.ReadFile(filepath.Join(configDir, "mcp.conf"))
	if err != nil {
		t.Fatalf("read mcp.conf: %v", err)
	}
	for _, want := range []string{`server: "canvas"`, "comfyloft-mcp", `proto-version: "` + mcpProtocolVersion + `"`} {
		if !strings.Contains(string(written), want) {
			t.Fatalf("mcp.conf = %q, want it to contain %q", written, want)
		}
	}
	if strings.Contains(string(written), strings.TrimPrefix(one, canvasSessionPrefix)) {
		t.Fatalf("mcp.conf names a session: %q", written)
	}

	// And the session, in the process's environment, pointing at the listener that is running now.
	if first.session != one {
		t.Fatalf("COMFYLOFT_SESSION = %q, want the canvas that opened the socket (%q)", first.session, one)
	}
	if first.endpoint != api.mcpURL {
		t.Fatalf("COMFYLOFT_MCP = %q, want %q", first.endpoint, api.mcpURL)
	}

	// A second session gets its own environment and the same file.
	two := canvasSession(t, server)
	openSocket(t, server, two)
	second := waitForEnv(t, envLog)
	if second.session != two || second.endpoint != first.endpoint {
		t.Fatalf("second spawn = %+v, want session %q at the same endpoint", second, two)
	}
	again, err := os.ReadFile(filepath.Join(configDir, "mcp.conf"))
	if err != nil {
		t.Fatalf("read mcp.conf: %v", err)
	}
	if string(again) != string(written) {
		t.Fatalf("mcp.conf changed between sessions: %q -> %q", written, again)
	}
}

// TestMCPRefusesABridgeItDoesNotSpeak: two binaries can be from different builds, and the failure has to
// name both sides instead of turning into a handshake EOF inside AlayaCore.
func TestMCPRefusesABridgeItDoesNotSpeak(t *testing.T) {
	_, server, _ := startMCPServer(t)

	post := func(bridge, session string) (int, string) {
		request, err := http.NewRequest(http.MethodPost, server.mcpURL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		if bridge != "" {
			request.Header.Set("X-Comfyloft-Bridge", bridge)
		}
		if session != "" {
			request.Header.Set("X-Comfyloft-Session", session)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		defer response.Body.Close()
		body := make([]byte, 512)
		n, _ := response.Body.Read(body)
		return response.StatusCode, string(body[:n])
	}

	if status, body := post("999", "canvas-1"); status != http.StatusBadRequest || !strings.Contains(body, "rebuild both") {
		t.Fatalf("a newer bridge answered %d %q, want a 400 that says to rebuild both", status, body)
	}
	if status, body := post("", "canvas-1"); status != http.StatusBadRequest || !strings.Contains(body, "comfyloft-mcp") {
		t.Fatalf("a bridge with no version answered %d %q, want a 400 naming the bridge", status, body)
	}
	if status, body := post(mcpstdio.Version, ""); status != http.StatusBadRequest || !strings.Contains(body, "X-Comfyloft-Session") {
		t.Fatalf("a bridge with no session answered %d %q, want a 400 naming the missing header", status, body)
	}
}

// TestMCPListenerIsLoopbackOnly: the endpoint must not be reachable from whatever address COMFYLOFT_SERVER_HOST
// names, so the address it reports has to be a loopback one.
func TestMCPListenerIsLoopbackOnly(t *testing.T) {
	_, server, _ := startMCPServer(t)
	host := strings.TrimPrefix(strings.TrimSuffix(strings.TrimPrefix(server.mcpURL, "http://"), ""), "")
	host = strings.Split(host, ":")[0]
	if host != "127.0.0.1" {
		t.Fatalf("MCP endpoint = %q, want a loopback address", server.mcpURL)
	}
}

// spawnEnv is what the fake agent recorded about one spawn.
type spawnEnv struct{ endpoint, session string }

// waitForEnv blocks until the fake agent has recorded one more spawn's environment.
func waitForEnv(t *testing.T, path string) spawnEnv {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	seen := 0
	for {
		if raw, err := os.ReadFile(path); err == nil {
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
			if strings.TrimSpace(lines[0]) != "" && len(lines) > seen {
				seen = len(lines)
				parts := strings.Split(lines[seen-1], "|")
				if len(parts) == 2 {
					return spawnEnv{endpoint: parts[0], session: parts[1]}
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the fake agent recorded no environment at %s", path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestToolsDescribeWhatTheCanvasAccepts: the schema is the only thing the model reads before it calls, so it
// has to describe the call the canvas will take. Two of them had drifted from the code beside them — #335 made
// `ungroup_nodes` take a group and refuse a member, and `create_node` makes a group, which the canvas's own
// create menu offers and the tool's own answer still described (#336).
func TestToolsDescribeWhatTheCanvasAccepts(t *testing.T) {
	server := newTestServer(t, newFakeComfy(t))
	found := map[string]mcpTool{}
	for _, tool := range server.mcpTools() {
		found[tool.Name] = tool
	}

	ungroup, ok := found["ungroup_nodes"]
	if !ok {
		t.Fatal("there is no ungroup_nodes tool")
	}
	if !strings.Contains(strings.ToLower(ungroup.Description), "dissolve") {
		t.Fatalf("ungroup_nodes does not say what it does to a group: %q", ungroup.Description)
	}
	// The sentence that was there before #335: a member id does not leave its group, it is refused.
	for _, gone := range []string{"it leaves the group it is in", "the nodes to take out of theirs"} {
		if strings.Contains(ungroup.Description, gone) {
			t.Fatalf("ungroup_nodes still promises %q: %q", gone, ungroup.Description)
		}
	}
	if strings.Contains(string(ungroup.InputSchema), "take out of theirs") {
		t.Fatalf("ungroup_nodes' argument still offers a member's id: %s", ungroup.InputSchema)
	}

	create, ok := found["create_node"]
	if !ok {
		t.Fatal("there is no create_node tool")
	}
	var schema struct {
		Properties struct {
			Type struct {
				Enum []string `json:"enum"`
			} `json:"type"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(create.InputSchema, &schema); err != nil {
		t.Fatalf("create_node's schema is not JSON: %v", err)
	}
	// A group is a type the canvas makes, so a schema without it and a description that explains it were
	// telling the model two different things.
	for _, want := range []string{"image", "video", "audio", "text", "group"} {
		if !slices.Contains(schema.Properties.Type.Enum, want) {
			t.Fatalf("create_node cannot be asked for %q: %v", want, schema.Properties.Type.Enum)
		}
	}
}
