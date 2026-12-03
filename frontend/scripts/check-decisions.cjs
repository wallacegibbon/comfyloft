#!/usr/bin/env node
// A citation must answer to something: every `#N` a comment, a test or a document points at has an entry in the
// record it names. Two records are read, because this tree keeps two: `docs/decisions.md`, where a number is a
// permanent address (#341), and `docs/known-issues.md`, where it is not (#375). None of the other gates can see
// this one.
//
// Why it is needed: `docs/decisions.md` says an entry whose subject is gone leaves with it — the file is a
// record of rules that are true now, not a graveyard. That rule is right, and it leaves a hole behind every
// time it is applied: three files cited `#312` for a decision #312's own commit never wrote down, and two
// comments cited numbers for entries the same rule had already deleted. A reader follows the number and finds
// nothing, which is worse than the sentence carrying no number at all: it reads like the rule was recorded
// somewhere and they have simply not found it yet.
//
// Which record a number belongs to: the one its own sentence names. `docs/known-issues.md #5` is answered by
// `docs/known-issues.md`, and a number with no name beside it means this file's own record, which is what every
// bare citation in the tree means. Without that, a known-issues citation is checked against the wrong file and
// passes for the wrong reason: one entry cited two known-issues numbers for two tags in the resource centre, both
// numbers answered, and what they answer today is the main-model override and the save queue — a rewrite of that
// list renumbered them out from under the sentence, and nothing about the citation reads as broken (#375).
//
// What counts: a `#N` written in **prose** — a comment in a source file, or a line of Markdown, this record
// included: an entry that cites an entry the record no longer has is the same broken pointer. A `#` in code
// is not a citation, and that is also what keeps hex colours out of the check: this tree writes them in strings
// (`style={{ background: "#242529" }}`), never in a comment.
//
// Usage: npm run check:decisions   (exits non-zero, naming the file, the number, and the record it was asked of)

const fs = require("fs");
const path = require("path");

const ROOT = path.resolve(__dirname, "..", "..");
const RECORDS = {
    decisions: path.join(ROOT, "docs", "decisions.md"),
    issues: path.join(ROOT, "docs", "known-issues.md"),
};

/** Every `## N.` heading in a record. Both records use the same heading shape. */
function entries(file) {
    const known = new Set();
    for (const match of fs.readFileSync(file, "utf8").matchAll(/^## (\d+)\./gm)) known.add(Number(match[1]));
    return known;
}

/** Every file a citation can live in: the canvas, its tests, the server, the tools, the gates themselves, and the
 *  documents — `README.md` last and explicitly, being the one a reader opens first and the one that sat outside
 *  this check while it cited a number the record had deleted. */
function sources() {
    const out = [];
    const skip = new Set(["node_modules", "dist", ".git", "canvases", "data", "bin"]);
    const walk = (dir) => {
        if (!fs.existsSync(dir)) return;
        for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
            const full = path.join(dir, entry.name);
            if (entry.isDirectory()) {
                if (!skip.has(entry.name)) walk(full);
            } else if (/\.(tsx?|cjs|go|md)$/.test(entry.name)) {
                out.push(full);
            }
        }
    };
    ["frontend/src", "frontend/tests", "frontend/scripts", "internal", "cmd", "tools", "docs"].forEach((dir) => walk(path.join(ROOT, dir)));
    out.push(path.join(ROOT, "README.md"));
    return out;
}

/** Where the prose on this line starts, or -1 when the line holds no prose. Markdown is prose all through. */
function proseStart(line, isMarkdown) {
    if (isMarkdown) return 0;
    const trimmed = line.trimStart();
    if (trimmed.startsWith("*") || trimmed.startsWith("/*")) return 0;
    const slash = line.indexOf("//");
    return slash;
}

const CITATION = /#(\d{1,3})(?![\d\w])/g;

// A citation naming its own record. The gap it allows is four characters at most: enough for the backtick and
// the bracket a citation is written inside (`docs/known-issues.md` (#5)), not enough to reach across a sentence
// and claim a number that belongs to a different record. The words alone count too — a citation spelled with the
// words for an issue entry reads exactly like the file-anchored form, and checking it against `docs/decisions.md`
// would be the same error.
const BOUND = [{ record: "issues", pattern: /known[- ]issues?(?:\.md)?[`'"\s(]{0,4}#(\d{1,3})(?![\d\w])/g }];

function main() {
    const known = { decisions: entries(RECORDS.decisions), issues: entries(RECORDS.issues) };
    const problems = [];
    const ask = (record, number, file, line) => {
        if (!known[record].has(number)) problems.push({ record, number, file: path.relative(ROOT, file), line });
    };
    for (const file of sources()) {
        const isMarkdown = file.endsWith(".md");
        fs.readFileSync(file, "utf8")
            .split("\n")
            .forEach((line, index) => {
                const start = proseStart(line, isMarkdown);
                if (start < 0) return;
                const prose = line.slice(start);
                const claimed = [];
                for (const { record, pattern } of BOUND) {
                    for (const match of prose.matchAll(pattern)) {
                        claimed.push(match);
                        ask(record, Number(match[1]), file, index + 1);
                    }
                }
                for (const match of prose.matchAll(CITATION)) {
                    const inside = claimed.some((c) => match.index >= c.index && match.index < c.index + c[0].length);
                    if (inside) continue;
                    ask("decisions", Number(match[1]), file, index + 1);
                }
            });
    }
    if (!problems.length) {
        const counts = Object.entries(known)
            .map(([record, set]) => `${record} ${set.size}`)
            .join(", ");
        console.log(`citation check passed: every #N cited in prose answers to the record it names (${counts})`);
        return;
    }
    console.error("citations with no entry:");
    for (const problem of problems) console.error(`    ${problem.record} #${problem.number}  ${problem.file}:${problem.line}`);
    console.error("failed: " + problems.length + " dangling citation(s). Write the entry, or drop the number from the sentence.");
    process.exit(1);
}

main();
