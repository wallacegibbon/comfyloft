import { describe, expect, it } from "vitest";

import { toolSubjectOf } from "@/lib/canvas/tool-argument";

// The tool names here are AlayaCore's as of message-version 25: `read`, `edit`, `write` and `shell`.
// They took the bare verb at 24 (from `read-file`, `write-file`, `edit-file`, `execute-command`) and
// `search-content` is gone outright — code search is `rg` through `shell` — so no case names it.
// The argument names are the v27 ones: `start`/`count`, not `start-line`/`num-lines`.

describe("what a tool call is about", () => {
    it("names the file a file tool touched", () => {
        expect(toolSubjectOf("read", '{"path":"frontend/src/main.tsx"}').subject).toBe("frontend/src/main.tsx");
        expect(toolSubjectOf("edit", '{"path":"a.go","old":"x","new":"y"}').subject).toBe("a.go");
        expect(toolSubjectOf("write", '{"path":"/tmp/a.txt","content":""}').subject).toBe("/tmp/a.txt");
    });

    it("names the command that was run", () => {
        expect(toolSubjectOf("shell", '{"command":"go test ./..."}').subject).toBe("go test ./...");
    });

    it("keeps a command on one line, whatever it was written with", () => {
        expect(toolSubjectOf("shell", '{"command":"go build ./...\\n  && go vet ./..."}').subject).toBe("go build ./... && go vet ./...");
    });

    it("says which part of the file a read asked for", () => {
        expect(toolSubjectOf("read", '{"path":"a.go","start":12,"count":40}').range).toBe("start=12, count=40");
        // A start with no count is where it began and nothing about where it ended.
        expect(toolSubjectOf("read", '{"path":"a.go","start":12}').range).toBe("start=12");
        // Zero is AlayaCore's "from the top" and "to the end", not a place in the file.
        expect(toolSubjectOf("read", '{"path":"a.go","start":0,"count":40}').range).toBe("count=40");
        expect(toolSubjectOf("read", '{"path":"a.go","start":0,"count":0}').range).toBe("");
        expect(toolSubjectOf("read", '{"path":"a.go"}').range).toBe("");
    });

    it("draws no range from the spelling the agent retired at 27", () => {
        // The hyphenated names match no field any more, so a call written with them keeps its subject and
        // loses only its range. Pinned because the failure is silent: the line still draws, and a reader
        // cannot tell a range that was not asked for from one this side stopped reading.
        expect(toolSubjectOf("read", '{"path":"a.go","start-line":12,"num-lines":40}')).toEqual({ subject: "a.go", range: "" });
    });

    it("has no range for a tool that takes none", () => {
        // Only a file read is about a place inside the file; a command is the whole command.
        expect(toolSubjectOf("shell", '{"command":"ls","start":12}').range).toBe("");
        expect(toolSubjectOf("write", '{"path":"a.go","count":3}').range).toBe("");
    });

    it("has nothing to say about a tool whose arguments are not words", () => {
        // The canvas's own tools: a node id is not something a reader can follow, and the panel they belong
        // to already says which node it is.
        expect(toolSubjectOf("read_node", '{"nodeId":"3f2a1b"}')).toEqual({ subject: "", range: "" });
        expect(toolSubjectOf("generate", '{"nodeId":"3f2a1b"}')).toEqual({ subject: "", range: "" });
    });

    it("has nothing to say before the arguments arrive, or when they are not arguments", () => {
        // The two frames of a call: the name, then the JSON. Between them there is only a name.
        expect(toolSubjectOf("read", undefined).subject).toBe("");
        expect(toolSubjectOf("read", "").subject).toBe("");
        expect(toolSubjectOf("read", '{"path":"a.go"').subject).toBe("");
        expect(toolSubjectOf("read", "not json").subject).toBe("");
        expect(toolSubjectOf("read", "null").subject).toBe("");
        expect(toolSubjectOf("read", '"a.go"').subject).toBe("");
    });

    it("has nothing to say when the field is missing, empty, or not a string", () => {
        expect(toolSubjectOf("read", "{}").subject).toBe("");
        expect(toolSubjectOf("read", '{"path":""}').subject).toBe("");
        expect(toolSubjectOf("read", '{"path":42}').subject).toBe("");
        expect(toolSubjectOf("shell", '{"command":"  "}').subject).toBe("");
    });

    it("draws no range without a subject to narrow", () => {
        // Numbers about a file it could not name are numbers about nothing.
        expect(toolSubjectOf("read", '{"start":12,"count":40}')).toEqual({ subject: "", range: "" });
        expect(toolSubjectOf("read", '{"path":"","count":40}')).toEqual({ subject: "", range: "" });
    });
});
