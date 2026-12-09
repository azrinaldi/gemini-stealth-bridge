package server

import (
	"strings"
	"testing"
)

// The title prompt arrives with whatever tool set the client currently has.
// Requiring no tools meant a thread appeared in the sidebar whose entire content
// was the titling instructions.
func TestTitleRequestDetectedWithTools(t *testing.T) {
	prompt := "You name conversations so the user can find them later in a list of past sessions.\n\n" +
		strings.Repeat("Filler instruction text. ", 60) +
		"\n\nHere is the first message of the conversation:\n\n<message>hello</message>\n\nReply with only the title."
	msgs := []map[string]any{{"role": "user", "content": prompt}}
	if !isLightweightTitleRequest(msgs) {
		t.Fatal("title prompt with tools attached was not detected")
	}
}

// A request that merely mentions titles in passing must still be treated as a
// real conversation.
func TestNormalPromptWithToolsNotTreatedAsTitle(t *testing.T) {
	cases := []string{
		"Add a title column and backfill it from the first message",
		"How should the session list name conversations?",
		"Implement the MUAZcd rename call in the client",
	}
	for _, c := range cases {
		if isLightweightTitleRequest([]map[string]any{{"role": "user", "content": c}}) {
			t.Fatalf("false positive: %q", c)
		}
	}
}
