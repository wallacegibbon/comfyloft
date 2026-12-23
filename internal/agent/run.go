package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Request is what one message carries, and the only two kinds of thing a user does: change a setting,
// or ask something. Both go into the agent's stdin, in this order — the choices first, then the words.
//
// Command is a name from AlayaCore's own vocabulary (`model-set`, `reasoning-level-set`, …) with the
// args it expects; the server forwards the pair without knowing what either means. Either half may be
// empty: a setting change carries a command and no prompt, a question carries a prompt and no command.
type Request struct {
	Prompt  string
	Images  []string // data URLs, sent before the prompt text
	Command string
	Args    string
}

// HasPrompt reports whether this request asks something, rather than only changing a setting. It is
// what tells a turn that ended from a command that was answered.
func (r Request) HasPrompt() bool {
	return strings.TrimSpace(r.Prompt) != "" || len(r.Images) > 0
}

// ErrGone is the process ending: there is nothing left to write to, and the canvas has to be told
// rather than left waiting on a socket that cannot speak.
var ErrGone = errors.New("agent: the process ended")

// writeRequest puts one request on the agent's stdin.
//
// Writing to a dead process is the other way a session ends, and it is the one that arrives first: the
// write fails with a broken pipe, before any read would notice the process is gone. So a failed write
// is ErrGone, not a transport error — it is the same fact the caller has to act on either way.
func writeRequest(proc *Process, req Request) error {
	if req.Command != "" {
		payload, err := json.Marshal(map[string]any{"command-id": commandID, "name": req.Command, "args": req.Args})
		if err != nil {
			return err
		}
		if err := proc.Write(TagCmdInput, string(payload)); err != nil {
			return fmt.Errorf("%w: %v", ErrGone, err)
		}
	}
	if req.HasPrompt() {
		for _, image := range req.Images {
			payload, err := json.Marshal(map[string]any{"type": "image", "uri": image})
			if err != nil {
				return err
			}
			if err := proc.Write(TagUserX, string(payload)); err != nil {
				return fmt.Errorf("%w: %v", ErrGone, err)
			}
		}
		for _, part := range splitForPrompt(req.Prompt) {
			payload, err := json.Marshal(map[string]any{"type": "text", "text": part})
			if err != nil {
				return err
			}
			if err := proc.Write(TagUserX, string(payload)); err != nil {
				return fmt.Errorf("%w: %v", ErrGone, err)
			}
		}
		if err := proc.Write(TagUserEnd, ""); err != nil {
			return fmt.Errorf("%w: %v", ErrGone, err)
		}
	}
	return nil
}

// splitForPrompt is one text part, or none. It exists so an empty prompt writes no frame at all rather
// than an empty one.
func splitForPrompt(prompt string) []string {
	if strings.TrimSpace(prompt) == "" {
		return nil
	}
	return []string{prompt}
}

// blockTimes is when each content block opened, as the agent's own frames said — keyed by the history id
// its frames carry.
//
// It is a table and not a "current block", because the opener and the fragments that follow are separate
// frames and a page may be told about one while it is still reading the other. It holds what the agent
// stated and nothing this side measured: a time invented here would be a different number from the one in
// the session file, and a panel that reloads would show an answer a different time than the one that
// watched it arrive.
type blockTimes map[string]string

// turnChange is what one frame did to the turn in flight.
//
// A turn begins at the send — the message is out, and the wait for its first word is already the wait on
// screen (#349) — and these are the agent's answers to it. Its two ends are its own: `beginTask` broadcasts
// the task as running before the work starts, and `handleTaskDone` broadcasts it as over when the task
// goroutine returns, for every task, an error included. That is why this side reads those frames instead of
// assuming them from what it wrote: a command (`:continue`) starts a task nothing here asked for.
//
// Two frames are about a message that will not be worked on at all, and they are what `turnStopped` reports:
// the agent refuses one (`SM error`, no task, no task-end) and drops one it had accepted but never started
// (the answer to a cancel, a `notice`, and no other frame). Nothing else would ever end those turns.
type turnChange int

const (
	turnUnchanged turnChange = iota
	turnBegan
	turnStopped
	turnEnded
)

// turnStep applies one frame and reports what it did to the turn — where it began, where it ended, or nothing.
// It is the whole of what reading an agent means: a frame is a frame, whatever asked for it.
func turnStep(state *startup, times blockTimes, frame *Frame, emit func(Event)) turnChange {
	switch frame.Tag {
	case TagUserX:
		// The agent echoing what the canvas sent. A user message comes from here and nowhere else, so
		// the panel has nothing of its own to draw — and nothing to keep in step with the transcript.
		if text, ok := userContent(frame.Value); ok {
			emit(Event{Type: "user", Text: text, Time: frameTime(frame.Value)})
		}
	case TagAssistantX:
		// A block's opening and closing frames. With deltas on both are empty and neither is news on its
		// own, but both name the instant the block opened at, and the fragments that ride between them
		// carry an id and no time — so this is where a streaming answer learns when it began.
		id, _, text, ok := contentDelta(frame.Value)
		if !ok || id == "" || strings.TrimSpace(text) != "" {
			return turnUnchanged
		}
		if at := frameTime(frame.Value); at != "" {
			times[id] = at
		}
	case TagAssistantXDelta:
		id, kind, text, ok := contentDelta(frame.Value)
		if !ok {
			return turnUnchanged
		}
		switch kind {
		case "text":
			emit(Event{Type: "delta", Text: text, Time: times[id]})
		case "reasoning":
			emit(Event{Type: "reasoning", Text: text, Time: times[id]})
		}
	case TagAssistantF, TagUserF:
		// A built-in tool runs inside AlayaCore: the call and its result both come back here, and the
		// server answers neither. They are drawn, not acted on.
		event, ok := toolCall(frame.Value)
		if frame.Tag == TagUserF {
			event, ok = toolResult(frame.Value)
		}
		if ok {
			emit(event)
		}
	case TagCmdOutput:
		// A command's answer. A command is not a turn — `:continue` answers its `CO` and *then* runs a task,
		// which announces itself — so this changes nothing here, with one exception: a cancel the agent
		// accepted. It stopped a task (whose own task-end frame is the end of that turn) or dropped a prompt
		// it had accepted and never started (which gets no frame at all but this answer and a `notice`), and
		// the session is what tells those apart (#349).
		id, ok, message := commandOutput(frame.Value)
		if id == cancelCommandID {
			if ok {
				return turnStopped
			}
			return turnUnchanged
		}
		if id != commandID {
			return turnUnchanged
		}
		emit(Event{Type: "command", OK: ok, Message: message})
	case TagSystemMsg:
		kind, data, ok := systemMessage(frame.Value)
		if !ok {
			return turnUnchanged
		}
		switch kind {
		case "model", "reasoning-level":
			// The agent announcing its own state: this is what the canvas displays.
			state.collect(kind, data)
			emit(Event{Type: stateEvent(kind), Active: state.active, Level: state.level})
		case "model-list":
			// The whole list, restated: `:model-load` re-reads `model.conf` and the agent then says what the
			// file holds, with the ids it has just assigned. A picker built from the startup broadcast alone
			// went on offering the old list — including models that had just been deleted.
			state.collect(kind, data)
			emit(state.event())
		case "task":
			// The agent's own account of the task: how full the context is and how fast the last step went,
			// and whether it is running. The two are one frame, so the numbers are relayed before the end of
			// the turn is read off them — the frame that ends it carries the final count and nothing is said
			// afterwards.
			//
			// Collected as well as relayed: this is the only frame that restates the count, and a page that
			// connects is told the session's last statement rather than the one from spawn — a summarize
			// moves that number by most of a conversation, and it moves it here (#346).
			state.collect(kind, data)
			if reported, ok := taskUsage(data); ok {
				emit(reported.event())
			}
			if over, known := taskInProgress(data); known {
				if over {
					return turnEnded
				}
				return turnBegan
			}
		case "session":
			// The process is closing: whatever task it had is not coming back, and the session's own end
			// releases the agent rather than leaving it "running" for the next page that asks.
			if sessionState(data) == "closed" {
				return turnEnded
			}
		case "steering":
			// A message sent while the agent was working: it says when it queued it and when it used it.
			var payload struct {
				Phase string `json:"phase"`
			}
			if json.Unmarshal(data, &payload) == nil && payload.Phase != "" {
				emit(Event{Type: "steering", Phase: payload.Phase})
			}
		case "notice":
			// The agent talking about its own work: summarizing, retrying, deferring a prompt. Not part
			// of the conversation and not a failure, so it is a kind of its own rather than an `error` —
			// and it is relayed while it happens, because it is only in the live stream.
			if text, ok := systemNotice(data); ok {
				emit(Event{Type: "notice", Text: text})
			}
		case "error":
			// A message the agent could not take (a malformed frame, a task it could not start) is an error
			// and no task: nothing will ever announce this turn's end, so the frame is reported as what it is
			// — the message coming back. A failure *inside* a turn the agent took arrives here too, and the
			// session leaves that turn alone: its own `done` is a frame away (#349).
			emit(systemError(data))
			return turnStopped
		default:
			state.collect(kind, data)
		}
	}
	return turnUnchanged
}

// commandID tags the command this request carries, so its CO is told apart from anything else.
const commandID = "1"

// stateEvent is the page's name for one of the agent's state frames.
//
// The page is told what the agent said, except where the two spellings differ, and they differ in one place:
// the agent says `reasoning-level` (v22 hyphenated every name it invents) and the panel has always been told
// `reasoning_level`. A page does not absorb a rename on the far side of a relay, and it does not have to
// translate a frame either — this is the one word where the two vocabularies part.
func stateEvent(kind string) string {
	if kind == "reasoning-level" {
		return "reasoning_level"
	}
	return kind
}

// cancelCommandID tags a cancel. It is not `commandID`: a cancel is the user's stop button rather than one of
// the settings a request carries, so its answer is not that request's and it is read for its own sake — it is
// how a prompt that never became a task is known to be gone (#349).
const cancelCommandID = "cancel"
