package agent

import "testing"

// TestTurnStepStampsADeltaWithTheTimeItsBlockOpened: a fragment carries an id and no time, so the
// instant a page draws for a streaming answer is the one the block's opening `AX` stated.
//
// This is the whole reason the opening frame is read at all on the live path. Reading a clock here
// instead — the moment the fragment arrived — would put a different number on screen from the one a
// reload reads out of the session file, and the gap is the model's time-to-first-token.
func TestTurnStepStampsADeltaWithTheTimeItsBlockOpened(t *testing.T) {
	times := blockTimes{}
	var got []Event
	emit := func(event Event) { got = append(got, event) }
	const opened = "2026-12-23T10:00:00Z"

	// A block opens empty, streams, and closes empty — the shape a v26 core writes with deltas on.
	turnStep(&startup{}, times, &Frame{Tag: TagAssistantX, Value: `{"id":"4","time":"` + opened + `","type":"text"}`}, emit)
	turnStep(&startup{}, times, &Frame{Tag: TagAssistantXDelta, Value: `{"id":"4","type":"text","text":"here is "}`}, emit)
	turnStep(&startup{}, times, &Frame{Tag: TagAssistantX, Value: `{"id":"4","time":"` + opened + `","type":"text"}`}, emit)
	turnStep(&startup{}, times, &Frame{Tag: TagAssistantXDelta, Value: `{"id":"4","type":"text","text":"the answer"}`}, emit)

	if len(got) != 2 {
		t.Fatalf("events = %+v, want the two fragments and nothing else", got)
	}
	for _, event := range got {
		if event.Time != opened {
			t.Errorf("%s event states %q, want the block's %q", event.Type, event.Time, opened)
		}
	}
	// Two blocks, two times: the table is keyed by the block, not "whatever block is current".
	times2 := blockTimes{}
	var second []Event
	turnStep(&startup{}, times2, &Frame{Tag: TagAssistantX, Value: `{"id":"5","time":"2026-12-23T10:00:09Z","type":"text"}`}, func(e Event) { second = append(second, e) })
	turnStep(&startup{}, times2, &Frame{Tag: TagAssistantXDelta, Value: `{"id":"5","type":"text","text":"later"}`}, func(e Event) { second = append(second, e) })
	if len(second) != 1 || second[0].Time != "2026-12-23T10:00:09Z" {
		t.Fatalf("second block = %+v, want its own time", second)
	}
}

// TestTurnStepLeavesAFrameWithNoTimeAlone: nothing on the wire named an instant, so nothing is stated.
// An SM `notice` or `error` is the everyday case, and a page draws no timestamp for it rather than
// borrowing one from the answer above.
func TestTurnStepLeavesAFrameWithNoTimeAlone(t *testing.T) {
	var got []Event
	emit := func(event Event) { got = append(got, event) }

	turnStep(&startup{}, blockTimes{}, &Frame{Tag: TagUserX, Value: `{"type":"text","text":"no time"}`}, emit)
	turnStep(&startup{}, blockTimes{}, &Frame{Tag: TagSystemMsg, Value: `{"type":"notice","data":{"text":"summarizing"}}`}, emit)

	if len(got) != 2 {
		t.Fatalf("events = %+v, want the echo and the notice", got)
	}
	for _, event := range got {
		if event.Time != "" {
			t.Errorf("%s event states %q, want no time", event.Type, event.Time)
		}
	}
}
