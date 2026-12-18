package agent

import (
	"strings"
	"testing"
)

// TestAutoSummarizeIsAFlagOnlyWhenAskedFor: the threshold is AlayaCore's own (`--auto-summarize`, a
// percentage of the context), and "the operator did not set one" is the absence of the argument rather
// than `--auto-summarize=0`. Both mean the same thing to the agent; only one of them is a statement the
// server had no business making.
//
// The tool name is AlayaCore's vocabulary, and it is written out here rather than named in words because
// the string is load-bearing: `--builtin-tools` names the tool `read` (message-version 24 retired
// `read-file`), and a name the agent does not know is refused at startup with no frame at all.
// `TestProductionToolsAreNamedAsTheAgentKnowsThem` holds that name to the binary itself.
func TestAutoSummarizeIsAFlagOnlyWhenAskedFor(t *testing.T) {
	for _, tc := range []struct {
		threshold int
		want      string
	}{
		{threshold: 0, want: "--rawio --builtin-tools=read"},
		{threshold: 65, want: "--rawio --builtin-tools=read --auto-summarize=65"},
		{threshold: 100, want: "--rawio --builtin-tools=read --auto-summarize=100"},
	} {
		args := SpawnOptions{Tools: "read", AutoSummarize: tc.threshold}.args()
		if got := strings.Join(args, " "); got != tc.want {
			t.Errorf("threshold %d: args = %q, want %q", tc.threshold, got, tc.want)
		}
	}
}
