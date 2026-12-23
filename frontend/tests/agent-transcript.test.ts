import { describe, expect, it } from "vitest";

import { referenceBlock, referenceLine } from "@/lib/canvas/agent-references";
import { agentIsWorking, agentRunState, formatMessageTime, queueFromFrame, resumeTurn, transcriptEvent, transcriptWindow, turnFromFrame, turnStartedAt, type ToolStep, type TranscriptMessage } from "@/lib/canvas/agent-transcript";
import type { AgentEvent } from "@/services/api/agent";

/**
 * The transcript is the arrival order, and nothing else decides it.
 *
 * These cover the shape that used to get this wrong: a tool call was a list hanging off the message and
 * was drawn above every sentence in it, so a call made between two sentences read as if it had come
 * before both. A message is a list of parts now, appended as the frames arrive (#221).
 */

/** One transcript, built by folding the frames through the reducer the panel uses. */
const fold = (...events: AgentEvent[]): TranscriptMessage[] => events.reduce<TranscriptMessage[]>((messages, event) => transcriptEvent(messages, event), []);

/** The parts of the one message there is, in the order they are drawn. */
const partsOf = (messages: TranscriptMessage[]): string[] => messages.flatMap((message) => message.parts.map((part) => (part.kind === "tool" ? `tool:${part.name}` : part.kind)));

const tool = (messages: TranscriptMessage[], callId: string): ToolStep => {
    for (const message of messages) {
        for (const part of message.parts) {
            if (part.kind === "tool" && part.callId === callId) return part;
        }
    }
    throw new Error(`no step for ${callId}`);
};

describe("the agent transcript", () => {
    it("draws a tool call where it happened, not at the top of the message", () => {
        const messages = fold(
            { type: "delta", text: "Let me look at the canvas." },
            { type: "tool_call", callId: "c1", name: "canvas_list_nodes" },
            { type: "tool_result", callId: "c1", output: "38 nodes", isError: false },
            { type: "delta", text: "There are 38 nodes." },
        );

        expect(messages).toHaveLength(1);
        // The sentences are two parts, not one, because the call happened between them — and the call is
        // drawn between them.
        expect(partsOf(messages)).toEqual(["text", "tool:canvas_list_nodes", "text"]);
        const [before, , after] = messages[0].parts;
        expect(before.kind === "text" && before.text).toBe("Let me look at the canvas.");
        expect(after.kind === "text" && after.text).toBe("There are 38 nodes.");
    });

    it("keeps the order of several calls and the sentences between them", () => {
        const messages = fold(
            { type: "delta", text: "one" },
            { type: "tool_call", callId: "a", name: "first" },
            { type: "tool_result", callId: "a", output: "", isError: false },
            { type: "delta", text: "two" },
            { type: "tool_call", callId: "b", name: "second" },
            { type: "delta", text: "three" },
        );

        expect(partsOf(messages)).toEqual(["text", "tool:first", "text", "tool:second", "text"]);
    });

    it("gives a message an id, and the next message one that sorts after it", () => {
        const messages = fold({ type: "user", text: "what is on the canvas?" }, { type: "delta", text: "38 nodes." }, { type: "done" }, { type: "user", text: "and the connections?" });

        const ids = messages.map((message) => message.id);
        expect(new Set(ids).size).toBe(ids.length);
        expect([...ids].sort()).toEqual(ids);
    });

    it("is one step for the two frames a call arrives in", () => {
        const messages = fold({ type: "tool_call", callId: "c1", name: "canvas_read_node" }, { type: "tool_call", callId: "c1", input: '{"nodeId":"n1"}' }, { type: "tool_result", callId: "c1", output: "a picture", isError: false });

        expect(partsOf(messages)).toEqual(["tool:canvas_read_node"]);
        expect(tool(messages, "c1")).toMatchObject({ name: "canvas_read_node", input: '{"nodeId":"n1"}', output: "a picture", state: "ok" });
    });

    it("says whether the call worked, from the result's own verdict", () => {
        const messages = fold({ type: "tool_call", callId: "ok", name: "read" }, { type: "tool_result", callId: "ok", isError: false }, { type: "tool_call", callId: "bad", name: "read" }, { type: "tool_result", callId: "bad", isError: true });

        expect(tool(messages, "ok").state).toBe("ok");
        expect(tool(messages, "bad").state).toBe("failed");
    });

    it("leaves a call the turn never answered as running, not as a failure", () => {
        const messages = fold({ type: "tool_call", callId: "c1", name: "read" }, { type: "delta", text: "stopped" }, { type: "done" });

        expect(tool(messages, "c1").state).toBe("running");
        expect(messages[0].streaming).toBe(false);
    });

    it("updates the result onto the call where it was made, however late it arrives", () => {
        const messages = fold({ type: "tool_call", callId: "c1", name: "read" }, { type: "delta", text: "after" }, { type: "tool_result", callId: "c1", output: "late", isError: false });

        expect(partsOf(messages)).toEqual(["tool:read", "text"]);
        expect(tool(messages, "c1")).toMatchObject({ output: "late", state: "ok" });
    });

    it("ignores a result for a call nobody made", () => {
        const messages = fold({ type: "delta", text: "hello" });
        expect(transcriptEvent(messages, { type: "tool_result", callId: "ghost", output: "x" })).toBe(messages);
    });

    it("keeps reasoning where it was thought, before the answer it led to", () => {
        const messages = fold({ type: "reasoning", text: "which one?" }, { type: "tool_call", callId: "c1", name: "read" }, { type: "delta", text: "this one" });

        expect(partsOf(messages)).toEqual(["reasoning", "tool:read", "text"]);
    });

    it("draws a system notice as a message of its own, where it arrived", () => {
        const messages = fold({ type: "delta", text: "Before." }, { type: "notice", text: "Summarizing conversation..." }, { type: "delta", text: "After." });

        expect(messages.map((message) => message.role)).toEqual(["assistant", "system", "assistant"]);
        expect(messages[1].parts).toEqual([{ kind: "text", text: "Summarizing conversation..." }]);
        // The answer a notice interrupted stops where it was: the words after it were said after it.
        expect(messages[0].streaming).toBe(false);
        expect(messages[2].streaming).toBe(true);
    });

    it("puts a message echoed mid-answer at the end, and the answer goes on below it", () => {
        // The echo is not this side's to schedule: it is drawn where it arrives. Text that comes after it
        // opens an answer below, rather than reaching back into the bubble above it.
        const messages = fold({ type: "delta", text: "Answering." }, { type: "user", text: "wait — use the blue one" }, { type: "delta", text: " Using blue." });

        expect(messages.map((message) => message.role)).toEqual(["assistant", "user", "assistant"]);
        const [first, , third] = messages;
        expect(first.parts).toEqual([{ kind: "text", text: "Answering." }]);
        expect(third.parts).toEqual([{ kind: "text", text: " Using blue." }]);
        expect(first.streaming).toBe(false);
        expect(third.streaming).toBe(true);
    });

    it("reads a user message the way it was typed, citations and all", () => {
        const block = referenceBlock("【画布引用】", [referenceLine("n1", "image", "补全背景", "一只猫")]);
        const messages = fold({ type: "user", text: `${block}@补全背景 再画一张` });

        expect(messages[0].parts).toEqual([{ kind: "text", text: "@补全背景 再画一张" }]);
        expect(messages[0].mentions).toEqual([{ id: "n1", label: "补全背景" }]);
    });

    it("replaces the transcript with the conversation the agent replayed", () => {
        const live = fold({ type: "delta", text: "a live answer" }, { type: "notice", text: "a live notice" });
        const replayed = transcriptEvent(live, {
            type: "history",
            history: [
                { type: "user", text: "hello" },
                { type: "reasoning", text: "what is this?" },
                { type: "tool_call", callId: "c1", name: "read" },
                { type: "tool_result", callId: "c1", output: "a file", isError: false },
                { type: "delta", text: "hi" },
            ],
        });

        // The replayed frames are the events a live turn sends, so the answer keeps its thinking and its
        // call — a reload shows what the first pass showed, not a stripped copy of it.
        expect(replayed.map((message) => message.role)).toEqual(["user", "assistant"]);
        expect(partsOf(replayed)).toEqual(["text", "reasoning", "tool:read", "text"]);
        expect(tool(replayed, "c1").state).toBe("ok");
        expect(replayed.every((message) => !message.streaming)).toBe(true);
    });

    it("opens nothing for a frame that says nothing", () => {
        expect(fold({ type: "delta", text: "" })).toEqual([]);
        expect(fold({ type: "done" })).toEqual([]);
    });
});

describe("the line that says the agent is working", () => {
    it("is on from the send, before any frame has come back", () => {
        // The stretch this exists for: the message is out, the model has not said anything, and the panel
        // used to look idle for as long as that took. Nothing in the transcript is what puts the line up.
        expect(agentIsWorking([], true)).toBe(true);
        expect(agentIsWorking(fold({ type: "user", text: "画一只猫" }), true)).toBe(true);
    });

    it("goes away once the answer has said something, because the words are the sign of life", () => {
        const messages = fold({ type: "user", text: "画一只猫" }, { type: "delta", text: "我看看画布。" });
        expect(agentIsWorking(messages, true)).toBe(false);
    });

    it("stays for a turn that has only called a tool, and for one that has only thought", () => {
        // Neither is an answer: a call is an action and reasoning is a path to the words, so there is still
        // nothing on screen saying the agent is alive.
        expect(agentIsWorking(fold({ type: "user", text: "画一只猫" }, { type: "tool_call", callId: "c1", name: "canvas_list_nodes" }), true)).toBe(true);
        expect(agentIsWorking(fold({ type: "user", text: "画一只猫" }, { type: "reasoning", text: "先看看节点" }), true)).toBe(true);
    });

    it("says nothing when no turn is running", () => {
        expect(agentIsWorking([], false)).toBe(false);
        expect(agentIsWorking(fold({ type: "user", text: "画一只猫" }, { type: "done" }), false)).toBe(false);
    });

    it("comes back for a message queued into a turn that has already spoken", () => {
        // The answer being written keeps it down, and the queue says so in its own line above the box — so a
        // second message does not stand the spinner back up beside it.
        const answered = fold({ type: "user", text: "画一只猫" }, { type: "delta", text: "我看看画布。" });
        expect(agentIsWorking(answered, true)).toBe(false);
        // Once that answer is closed by the next thing said, the tail is no longer a streaming answer and
        // the words that follow have not arrived yet.
        const queued = fold({ type: "user", text: "画一只猫" }, { type: "delta", text: "我看看画布。" }, { type: "user", text: "顺便放大" });
        expect(agentIsWorking(queued, true)).toBe(true);
    });
});

/**
 * One line for the running turn.
 *
 * The wait and the queue used to be two rows with a spinner each, in two places, so a message queued
 * mid-turn drew two spinners and the wait could scroll out of sight (#315). The cases below are the
 * combinations that are possible, and each says what the single row has to show: neither fact may replace
 * the other, and nothing is drawn for nothing.
 */
describe("the one line the running turn is drawn as", () => {
    it("is the wait alone when nothing is queued", () => {
        expect(agentRunState(true, 0)).toBe("waiting");
        // A count cannot go below zero, but a row is not worth drawing on the chance that it does.
        expect(agentRunState(true, -1)).toBe("waiting");
    });

    it("keeps the wait and adds the queue to it, rather than one replacing the other", () => {
        expect(agentRunState(true, 2)).toBe("waiting-queued");
    });

    it("still shows the queue once the answer has started, because the queue outlives the wait", () => {
        // The pair that makes this a function and not two conditions in the JSX: `agentIsWorking` goes false
        // as soon as the answer has words, and a message queued behind that answer is still waiting to go in.
        const answering = fold({ type: "user", text: "画一只猫" }, { type: "delta", text: "我看看画布。" });
        expect(agentRunState(agentIsWorking(answering, true), 1)).toBe("queued");
        // And queued into a turn that has not spoken since: both, from the same two facts.
        const spoken = fold({ type: "user", text: "画一只猫" }, { type: "delta", text: "我看看画布。" }, { type: "user", text: "顺便放大" });
        expect(agentRunState(agentIsWorking(spoken, true), 1)).toBe("waiting-queued");
    });

    it("draws nothing for a turn that is not running and a queue that is empty", () => {
        expect(agentRunState(false, 0)).toBe("idle");
    });
});

/**
 * What one frame does to the queue that line is drawn from.
 *
 * The queue is not a tally the page keeps. The agent states a phase per message it takes and never a size, so
 * the session counts those announcements and states the size with every frame that mentions the queue (#345).
 * Two directions used to be wrong in opposite ways, and both are checked here: a page that reloaded into a
 * turn had no queue to show while one was waiting, and a page that watched a turn end kept showing a queue the
 * session had already forgotten — with no stop button beside it, since the turn was really over (#362).
 */
describe("the queue a running turn is told about", () => {
    it("is the size the frame states, never a difference the page works out", () => {
        expect(queueFromFrame({ type: "steering", phase: "queued", queued: 1 }, 0)).toBe(1);
        expect(queueFromFrame({ type: "steering", phase: "queued", queued: 2 }, 1)).toBe(2);
        // One `delivered` for the whole batch, because the agent inserts them together: the frame that ends a
        // submission ends the queue, it does not take one message out of it.
        expect(queueFromFrame({ type: "steering", phase: "delivered", queued: 0 }, 2)).toBe(0);
        // `queued` is omitted when it is zero, so a frame that mentions the queue and states no size states
        // none — a page that read the absence as "no news" would keep a queue that is gone.
        expect(queueFromFrame({ type: "steering", phase: "refused" }, 2)).toBe(0);
    });

    it("comes back with the frame that opens the socket, so a reload joins the queue it landed in", () => {
        expect(queueFromFrame({ type: "turn", running: true, elapsedMs: 90_000, queued: 2 }, 0)).toBe(2);
        // The same frame on a session holding nothing says nothing is held, and that answer outranks whatever
        // this page last saw.
        expect(queueFromFrame({ type: "turn", running: false }, 2)).toBe(0);
    });

    it("goes with the turn, because a queue is messages waiting for a task", () => {
        expect(queueFromFrame({ type: "done" }, 2)).toBe(0);
        // A refusal ends the turn its message opened (#349), and a socket going away forgets what the next
        // one will restate.
        expect(queueFromFrame({ type: "error", message: "这一轮不能插入" }, 2)).toBe(0);
        expect(queueFromFrame({ type: "closed" }, 2)).toBe(0);
        // The pair this is the fix for: the row has to fall silent with the turn, which is what a page
        // reloading at the same instant was already told.
        expect(agentRunState(false, queueFromFrame({ type: "done" }, 2))).toBe("idle");
    });

    it("is left alone by every frame that says nothing about it", () => {
        const unrelated: AgentEvent[] = [
            { type: "delta", text: "再看一眼画布。" },
            { type: "tool_call", callId: "c1", name: "canvas_list_nodes" },
            { type: "usage", contextTokens: 1200, stepTps: 3.5 },
        ];
        for (const event of unrelated) {
            expect(queueFromFrame(event, 2)).toBe(2);
        }
    });
});

/**
 * Where the seconds above start.
 *
 * The number used to be counted from the moment the row appeared, which is the page's own lifetime and not the
 * turn's: a reload mid-turn showed `Working… 0s` again for a turn that had been silent for a minute — in exactly
 * the case the number exists for, telling a thinking agent from a hung one (#342). The session states how old the
 * turn is on every connection, so the start survives what the page cannot.
 */
describe("the instant the running turn began", () => {
    it("is the session's age subtracted from this page's clock, so a reload continues the count", () => {
        // The frame says the turn had been running twelve seconds when it arrived; a page that joins it shows
        // twelve and keeps going from there, not zero.
        const now = 100_000;
        expect(Math.floor((now - turnStartedAt(12_000, now)) / 1000)).toBe(12);
    });

    it("is now for a turn that has just begun, absent field and all", () => {
        // `elapsedMs` is omitted when it is zero — a turn this frame is the first news of — and an older
        // session does not send it at all. Both mean "count from here".
        expect(turnStartedAt(0, 5_000)).toBe(5_000);
        expect(turnStartedAt(undefined, 5_000)).toBe(5_000);
    });

    it("never lands in the future, whatever a bad frame says about the age", () => {
        // A start after `now` would make the count wait before it began; an age below zero is no age.
        expect(turnStartedAt(-4_000, 5_000)).toBe(5_000);
    });

    it("keeps the turn this page opened when a frame written before the send answers later", () => {
        // The frame is written when the socket opens and the send follows it, so a frame that arrives after the
        // message went out is older news — and the panel used to obey it, taking the row and its clock off the
        // screen until the provider's first word came back (#349).
        const mine = { startedAt: 1_000 };
        expect(turnFromFrame(mine, null)).toBe(mine);
        expect(turnFromFrame(mine, { startedAt: 900 })).toBe(mine);
    });

    it("takes the frame's turn when the page has none of its own", () => {
        // A page that joins a turn somebody else's send opened: the frame is the only instant there is.
        const stated = { startedAt: 4_000 };
        expect(turnFromFrame(null, stated)).toBe(stated);
        expect(turnFromFrame(null, null)).toBe(null);
    });
});

describe("the tail a long conversation is drawn from", () => {
    const message = (index: number): TranscriptMessage => ({ id: `m${index}`, role: "assistant", parts: [{ kind: "text", text: `第 ${index} 条` }], mentions: [], streaming: false, time: "" });

    it("a conversation that fits is drawn whole, with nothing hidden", () => {
        const messages = [message(1), message(2)];
        expect(transcriptWindow(messages, 20)).toEqual({ shown: messages, hidden: 0 });
        // The same array back, so a caller comparing identity does not re-render for nothing.
        expect(transcriptWindow(messages, 20).shown).toBe(messages);
    });

    it("the newest message is always inside the window, because it is the one being written", () => {
        const messages = Array.from({ length: 50 }, (_, index) => message(index));
        const { shown, hidden } = transcriptWindow(messages, 20);
        expect(hidden).toBe(30);
        expect(shown[shown.length - 1].id).toBe("m49");
        expect(shown[0].id).toBe("m30");
    });

    it("a window is never so small that it hides the answer being written", () => {
        // Not a number the panel passes — but a total function whose smallest window still keeps the newest
        // message is one fewer way for the panel to draw an empty conversation while the agent is typing.
        const messages = [message(1), message(2)];
        expect(transcriptWindow(messages, 0).shown.map((each) => each.id)).toEqual(["m2"]);
        expect(transcriptWindow(messages, -5).shown.map((each) => each.id)).toEqual(["m2"]);
    });
});

describe("a page that comes back in the middle of a turn", () => {
    it("keeps writing into the answer that was already started", () => {
        // What a reload draws: the conversation so far, every message finished, and then the frame that says
        // a turn is still running. The rest of the answer belongs to the same message.
        const replayed = fold({ type: "user", text: "整理一下布局" }, { type: "delta", text: "画布已整理完毕" });
        const resumed = resumeTurn(replayed);
        const messages = transcriptEvent(resumed, { type: "delta", text: "，现在聚焦到最终视频：" });

        expect(messages.map((message) => message.role)).toEqual(["user", "assistant"]);
        const answer = messages[1];
        expect(answer.streaming).toBe(true);
        expect(answer.parts).toHaveLength(1);
        expect(answer.parts[0].kind === "text" && answer.parts[0].text).toBe("画布已整理完毕，现在聚焦到最终视频：");
    });

    it("leaves a conversation that ended where it is", () => {
        const messages = fold({ type: "user", text: "画一只猫" }, { type: "delta", text: "好了" });
        expect(resumeTurn(messages)).toBe(messages);
    });

    it("never makes the person's own words an answer", () => {
        // A turn that has just begun: the last thing on screen is the prompt, and nothing has been said yet.
        const messages = fold({ type: "user", text: "画一只猫" });
        expect(resumeTurn(messages)).toBe(messages);
        expect(resumeTurn([])).toEqual([]);
    });
});

describe("the time a message carries", () => {
    /**
     * Every message is dated with the instant the agent stated for it, and nothing else.
     *
     * The agent's own interface dates a message the same way and for the same reason: the number is the
     * one on the frame, so a conversation reloaded from its session file reads the hour it was said
     * rather than the hour it was re-read. A page clock would be a different number, and the gap would
     * be the model's time-to-first-token.
     */
    it("a bubble takes the time of the frame that opened it, and later frames do not move it", () => {
        const messages = fold({ type: "user", text: "hi", time: "2026-12-23T10:00:00Z" }, { type: "delta", text: "one", time: "2026-12-23T10:00:05Z" }, { type: "delta", text: " two", time: "2026-12-23T10:00:31Z" });
        expect(messages.map((message) => message.time)).toEqual(["2026-12-23T10:00:00Z", "2026-12-23T10:00:05Z"]);
    });

    it("a notice or an error carries none, because no SM frame names an instant", () => {
        const messages = fold({ type: "notice", text: "summarizing" }, { type: "error", message: "refused" });
        expect(messages.map((message) => message.time)).toEqual(["", ""]);
    });

    it("is drawn the way the agent's own interface draws it — MM/DD HH:MM:SS, no year", () => {
        // Pinned through a fixed offset so the assertion does not depend on the machine's zone.
        const at = new Date("2026-12-23T16:32:07+08:00");
        const two = (value: number) => String(value).padStart(2, "0");
        const want = `${two(at.getMonth() + 1)}/${two(at.getDate())} ${two(at.getHours())}:${two(at.getMinutes())}:${two(at.getSeconds())}`;
        expect(formatMessageTime("2026-12-23T16:32:07+08:00")).toBe(want);
        // A message with no instant, and a value that is not one, both draw nothing.
        expect(formatMessageTime("")).toBe("");
        expect(formatMessageTime("not a time")).toBe("");
    });
});
