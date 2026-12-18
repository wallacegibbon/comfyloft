package agentconf

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// The keys of one `model.conf` block, spelled as AlayaCore's `config` tags spell them. The order they are
// written in is also the order AlayaCore's own writer emits: the field order of its `modelConfig` struct.
//
// Every one of these is hyphenated, which is v22's rule for a name the project invents: `mcp.conf` was
// always kebab-case and `model.conf` was not, so one rule now covers both files and the wire vocabulary
// beside them.
const (
	keyName            = "name"
	keyProtocolType    = "protocol-type"
	keyBaseURL         = "base-url"
	keyAPIKey          = "api-key"
	keyModelID         = "model-id"
	keyContextLimit    = "context-limit"
	keyMaxTokens       = "max-tokens"
	keyReasoning0      = "reasoning-0"
	keyReasoning1      = "reasoning-1"
	keyReasoning2      = "reasoning-2"
	keyReasoningField  = "reasoning-field"
	keySerialToolCalls = "serial-tool-calls"
	keyInputModalities = "input-modalities"
)

// reasoningKeys are the three blocks, by level.
var reasoningKeys = [3]string{keyReasoning0, keyReasoning1, keyReasoning2}

// beforeV22 is the spelling each of these keys had before AlayaCore's v22, mapped to the key it is now.
//
// This is a rename of one setting, not a second setting: the same value under the name it had. AlayaCore
// keeps no compatibility layer for it and ships a script that rewrites a file in place, but this editor is
// what writes the file, and it is the one place a `model.conf` can be repaired from — a reader that could not
// see the models in an existing file would leave every save refused for a field the form cannot fill, and the
// operator would be back to a text editor. So an old key is read as what it always was, said once per block,
// and written back in this build's spelling: the first save converts the file, and no line survives it twice.
var beforeV22 = map[string]string{
	"protocol_type":     keyProtocolType,
	"base_url":          keyBaseURL,
	"api_key":           keyAPIKey,
	"model_name":        keyModelID,
	"model_id":          keyModelID,
	"context_limit":     keyContextLimit,
	"max_tokens":        keyMaxTokens,
	"reasoning_0":       keyReasoning0,
	"reasoning_1":       keyReasoning1,
	"reasoning_2":       keyReasoning2,
	"reasoning_field":   keyReasoningField,
	"serial_tool_calls": keySerialToolCalls,
	"input_modalities":  keyInputModalities,
}

// Model is one block of `model.conf`: every field AlayaCore reads from it.
//
// The zero value is an entry that states nothing, which is not a model — `Validate` says so. `APIKey` is the
// one field no canvas is ever shown; it is read so a rewrite can put it back, and it is why this file is
// written with a mode only its owner can read.
type Model struct {
	Name         string
	ProtocolType string
	BaseURL      string
	APIKey       string
	// ModelID is the identifier the endpoint resolves, beside `Name`, which is the label a person reads. v22
	// renamed it from `model_name`: the two are not the same thing, and the old name said the wrong one.
	ModelID         string
	ContextLimit    int
	MaxTokens       int
	Reasoning0      json.RawMessage
	Reasoning1      json.RawMessage
	Reasoning2      json.RawMessage
	ReasoningField  string
	SerialToolCalls bool
	// InputModalities is nil for a model that declares nothing — the protocol decides what it is sent — and
	// an empty slice for one that declares it takes no media. The two are different settings (`[]` and
	// `["text"]` are one model), which is why this is a slice and not a list with a separate switch.
	InputModalities []string

	// extra is every line of this block that this package does not own: a comment, a key a newer AlayaCore
	// understands, a known key whose value would not parse. Written back verbatim at the end of the block,
	// so a save from the canvas cannot delete a line the canvas has never seen. Struct assignment carries it
	// along, which is what lets an edit start from the stored entry and change only the fields it means to.
	extra []string
}

// ParseModels reads `model.conf`.
//
// It never fails: a file whose lines do not parse is still a list of models with some of their lines kept as
// written, and `problems` says which, because the editor is the one place a broken `model.conf` can be
// repaired from — an agent that will not start on it cannot be asked anything (`internal/app/session.go` in
// AlayaCore). A block with neither `name` nor `model-id` is not a model: AlayaCore skips it on load, so it
// is skipped here rather than shown as an empty row.
func ParseModels(content []byte) (models []Model, problems []string) {
	for _, lines := range blocks(string(content)) {
		fields, others, blockProblems := parseBlock(lines)
		model, readProblems := readModel(fields, &others)
		model.extra = others
		blockProblems = append(blockProblems, readProblems...)
		if model.Name == "" && model.ModelID == "" {
			continue
		}
		models = append(models, model)
		who := fmt.Sprintf("model %d", len(models))
		if model.Name != "" {
			who = fmt.Sprintf("model %d (%q)", len(models), model.Name)
		}
		for _, problem := range blockProblems {
			problems = append(problems, who+": "+problem)
		}
	}
	return models, problems
}

// readModel turns one block's fields into a model, keeping what might still mean something and saying what it
// had to drop.
//
// A line this build cannot read is dropped and reported, not carried: AlayaCore cannot use it either — it
// reports the same value and keeps the field at its zero (`context-limit: 262144k` is a model with no limit,
// measured against the real binary) — and carrying it would state the same key twice the moment the user types
// the value the form was showing as empty. What is *kept* is what another reader might use: a comment, and a key
// this build does not know, which a newer AlayaCore may well read.
//
// A key this build used to spell differently is neither: it is the setting under the name it had, read into the
// same field and reported once for the block, so that the next save writes one spelling and not two.
func readModel(fields []field, extra *[]string) (Model, []string) {
	var model Model
	var problems []string
	// `seen` is by the key this build spells, so a block that states both spellings of one setting is caught
	// here rather than written with both. The first is the value, as a duplicate raw key is in `parseBlock`.
	seen := map[string]bool{}
	renamed := 0
	for _, f := range fields {
		key, older := beforeV22[f.key]
		if !older {
			key = f.key
		} else {
			renamed++
		}
		if seen[key] {
			problems = append(problems, "duplicate key "+strconv.Quote(f.key)+": the first value is kept, this line is dropped")
			continue
		}
		seen[key] = true
		// `keep` is for the two things that stay in the file; `drop` is for a value nobody can use.
		keep := func(problem string) {
			*extra = append(*extra, f.raw)
			problems = append(problems, problem)
		}
		drop := func(problem string) {
			problems = append(problems, problem)
		}
		switch key {
		case keyName:
			model.Name = f.value
		case keyProtocolType:
			model.ProtocolType = f.value
		case keyBaseURL:
			model.BaseURL = f.value
		case keyAPIKey:
			model.APIKey = f.value
		case keyModelID:
			model.ModelID = f.value
		case keyReasoningField:
			model.ReasoningField = f.value
		case keyContextLimit, keyMaxTokens:
			// An empty value is "unset" to AlayaCore (`setField` returns on one), so `context-limit:` is a
			// model with no limit rather than a broken line.
			if f.value == "" {
				continue
			}
			value, err := strconv.Atoi(f.value)
			if err != nil {
				drop(fmt.Sprintf("%s: %q is not a number — dropped, so the model has none", f.key, f.value))
				continue
			}
			if key == keyContextLimit {
				model.ContextLimit = value
			} else {
				model.MaxTokens = value
			}
		case keySerialToolCalls:
			switch strings.ToLower(f.value) {
			case "", "false", "0", "no", "off":
			case "true", "1", "yes", "on":
				model.SerialToolCalls = true
			default:
				drop(fmt.Sprintf("%s: %q is not true or false — dropped, so the model runs its tools in parallel", f.key, f.value))
			}
		case keyReasoning0, keyReasoning1, keyReasoning2:
			if f.value == "" {
				continue
			}
			var object map[string]any
			if err := json.Unmarshal([]byte(f.value), &object); err != nil || object == nil {
				drop(fmt.Sprintf("%s: %q is not a JSON object — dropped", f.key, f.value))
				continue
			}
			block := json.RawMessage(f.value)
			switch key {
			case keyReasoning0:
				model.Reasoning0 = block
			case keyReasoning1:
				model.Reasoning1 = block
			default:
				model.Reasoning2 = block
			}
		case keyInputModalities:
			if f.value == "" {
				continue
			}
			var list []string
			if err := json.Unmarshal([]byte(f.value), &list); err != nil {
				drop(fmt.Sprintf("%s: %q is not a JSON array — dropped", f.key, f.value))
				continue
			}
			model.InputModalities = list
		default:
			// A key this build does not write: kept as it stands, because a newer AlayaCore may read it, and
			// dropping it would be this server deleting a setting it has never heard of. Reported as a note
			// rather than a fault — AlayaCore will have its own opinion at the next start.
			keep(fmt.Sprintf("%s: not a key this build writes — kept as written", f.key))
		}
	}
	if renamed > 0 {
		// One sentence for the block, not one per line: the file is in the older vocabulary, and what will
		// happen to it is the same for every line in it.
		problems = append(problems, fmt.Sprintf("%d key(s) are spelled the way `model.conf` was written before v22 — read as they were, and written back in this build's", renamed))
	}
	return model, problems
}

// FormatModels writes a list as `model.conf`: AlayaCore's field order, its `omitempty` rules, and every line
// this build did not write put back where it came from.
func FormatModels(models []Model) []byte {
	formatted := make([]string, 0, len(models))
	for _, model := range models {
		formatted = append(formatted, model.format())
	}
	return joinBlocks(formatted)
}

func (m Model) format() string {
	var w blockWriter
	// The five strings have no `omitempty` in AlayaCore's struct, so they are always stated — `api-key: ""`
	// is how a model with no key says so, and it is what the model list reports back as `hasKey: false`.
	w.line(keyName, quote(m.Name))
	w.line(keyProtocolType, quote(m.ProtocolType))
	w.line(keyBaseURL, quote(m.BaseURL))
	w.line(keyAPIKey, quote(m.APIKey))
	w.line(keyModelID, quote(m.ModelID))
	if m.ContextLimit != 0 {
		w.line(keyContextLimit, strconv.Itoa(m.ContextLimit))
	}
	if m.MaxTokens != 0 {
		w.line(keyMaxTokens, strconv.Itoa(m.MaxTokens))
	}
	for level, block := range [3]json.RawMessage{m.Reasoning0, m.Reasoning1, m.Reasoning2} {
		if len(block) > 0 {
			w.line(reasoningKeys[level], string(block))
		}
	}
	if m.ReasoningField != "" {
		w.line(keyReasoningField, quote(m.ReasoningField))
	}
	if m.SerialToolCalls {
		w.line(keySerialToolCalls, "true")
	}
	if m.InputModalities != nil {
		// `[]` and `["text"]` are one model to AlayaCore, and `[]` has to stay `[]`: an absent line would
		// mean "not declared", which is a different setting (a model the protocol sends media to).
		list, _ := json.Marshal(m.InputModalities)
		w.line(keyInputModalities, string(list))
	}
	for _, line := range m.extra {
		w.raw(line)
	}
	return w.String()
}

// Validate reports what would make AlayaCore skip this entry on load, so a file this server writes is a file
// every later process can use.
//
// The rules are AlayaCore's `validateModel` and `baseURLProblem` (`internal/agent/model_manager.go` there),
// field for field: a block with neither a name nor a model id is dropped whole, then `protocol-type`,
// `base-url`, `api-key` and `model-id` are required, the protocol has to be one this build dispatches on —
// matched exactly, as it is there, where it used to be matched case-insensitively — and the input modalities
// have to be words it knows. They are copied rather than guessed because the failure they prevent is silent: a
// rejected block is a model that disappears from the picker, and the only trace is a line on the agent's
// stderr at the next start.
//
// `api-key` is required since v23, though nothing on the wire moved for it: every provider refuses an empty key
// when it is built, so a block without one loaded, appeared in the picker and failed on its first use. A local
// endpoint that wants no key takes a placeholder string, which is the agent's own advice for it.
func (m Model) Validate() []string {
	var problems []string
	if m.Name == "" && m.ModelID == "" {
		problems = append(problems, "a model needs a name")
	}
	if m.ProtocolType == "" {
		problems = append(problems, "missing required field protocol-type ("+strings.Join(protocolTypes, ", ")+")")
	} else if !knownProtocolType(m.ProtocolType) {
		problems = append(problems, fmt.Sprintf("unknown protocol-type %q (expected one of %s)", m.ProtocolType, strings.Join(protocolTypes, ", ")))
	}
	switch {
	case m.BaseURL == "":
		problems = append(problems, "missing required field base-url")
	case baseURLProblem(m.BaseURL) != "":
		problems = append(problems, fmt.Sprintf("invalid base-url %q: %s", m.BaseURL, baseURLProblem(m.BaseURL)))
	}
	if m.APIKey == "" {
		problems = append(problems, "missing required field api-key")
	}
	if m.ModelID == "" {
		problems = append(problems, "missing required field model-id")
	}
	for _, modality := range m.InputModalities {
		if !knownModalities[modality] {
			problems = append(problems, fmt.Sprintf("unknown input-modalities value %q (expected some of %s)", modality, modalityWords))
		}
	}
	for level, block := range [3]json.RawMessage{m.Reasoning0, m.Reasoning1, m.Reasoning2} {
		if len(block) == 0 {
			continue
		}
		var object map[string]any
		if err := json.Unmarshal(block, &object); err != nil || object == nil {
			problems = append(problems, reasoningKeys[level]+" must be a JSON object")
		}
	}
	return problems
}

// protocolTypes is the vocabulary `protocol-type` is drawn from, in AlayaCore's declaration order: the
// protocols it dispatches on, each naming a wire rather than a vendor — `openai-chat-completions` is what
// DeepSeek, Qwen and Ollama serve too. v22 renamed the two words that named a vendor and added two
// protocols; a file naming `openai` or `anthropic` is rejected at load.
var protocolTypes = []string{
	"openai-chat-completions",
	"openai-responses",
	"anthropic-messages",
	"google-generate-content",
}

// knownProtocolType reports whether this names a protocol AlayaCore speaks, exactly — it lowercases nothing,
// which is what changed at v22 (`protocol.KnownProtocolType` there).
func knownProtocolType(protocol string) bool {
	for _, known := range protocolTypes {
		if protocol == known {
			return true
		}
	}
	return false
}

// knownModalities is the vocabulary `input-modalities` is drawn from — AlayaCore's `protocol.PlaneKinds` for
// the user plane. `text` costs nothing to list and is never filtered; the other four are the media a message
// can carry.
var knownModalities = map[string]bool{
	"text": true, "image": true, "video": true, "audio": true, "document": true,
}

const modalityWords = "text, image, video, audio, document"

// baseURLProblem explains why an address cannot be a request target, or returns "" when it can.
//
// A URL parse alone is not a check: `localhost:11434` and `api.example.com/v1` both parse, as a relative
// reference, and the failure then surfaces from inside a task as "unsupported protocol scheme" — a sentence
// that names neither the file nor the line. The three questions here are the ones a request will ask anyway.
func baseURLProblem(raw string) string {
	address := strings.TrimSpace(raw)
	parsed, err := url.Parse(address)
	switch {
	case err != nil:
		return err.Error()
	case parsed.Scheme == "":
		return "it has no scheme (expected an absolute URL such as https://api.example.com/v1)"
	case parsed.Scheme != "http" && parsed.Scheme != "https":
		// A host and port written as a URL parses with the host as the scheme, so showing the corrected form
		// is the shortest way to say what went wrong.
		return fmt.Sprintf("scheme %q is not http or https — for a host and port, write %q", parsed.Scheme, "https://"+address)
	case parsed.Host == "":
		return "it names no host"
	}
	return ""
}
