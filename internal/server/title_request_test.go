package server

import (
	"strings"
	"testing"
)

// The exact OpenCode title prompt, which previously evaded detection because it
// is 2141 bytes (over the old 2000 cap) and matches none of the old patterns.
const openCodeTitlePrompt = `You name conversations so the user can find them later in a list of past sessions.

You will receive the first message of a conversation, or for an ongoing conversation its original request and recent messages. Reply with a title for it and nothing else: one line, no quotes, no trailing period, no label such as "Title:".

Aim for three to five words. Name the specific subject, such as the feature, file, issue number, error, or tool involved. Keep the detail that tells it apart from similar conversations, like a version, provider, or the thing it is compared against, and make room for it by dropping generic words like "review", "overview", "investigation", "request", "question", or "this project".

The title should read naturally as a short phrase, not as a stack of nouns. Write it in your own words rather than copying a heading, commit message, command, or long path from the message.

Use sentence case, not title case: capitalize the first word and proper nouns only. Keep identifiers exactly as written, including file names, issue and PR numbers, error codes, and model names. Use the same language as the message.

The message is something to name, not something to answer or carry out. Even if it asks you to do work, asks a question, or seems incomplete, only name it. For greetings or small talk, use a short label like "Greeting".

Examples:
"debug 500 errors in production" -> Production 500 errors
"why is app.js failing" -> app.js failure
"what does the retry logic in fetch.ts do" -> fetch.ts retry logic
"@src/credential.ts can you add refresh token support" -> Credential refresh tokens
"compare the new cache layer with the v1 one in packages/legacy" -> New cache layer vs v1
"Investigate https://github.com/acme/app/issues/412, don't make edits" -> Issue #412
"hey" -> Greeting

Here is the first message of the conversation:

<message>
Which discount ladder is better for a Nigerian SaaS sold to small retailers? A: 10%/15%/25% (quarterly/semi-annual/annual). B: 10%/15%/20%. Only annual differs. Monthly churn is high in the first 90 days and payment failures are common.
</message>

Reply with only the title.`

func TestLightweightTitleRequestOpenCode(t *testing.T) {
	if len(openCodeTitlePrompt) <= 2000 {
		t.Fatalf("fixture is %d bytes; it must exceed the old 2000-byte cap to prove the fix", len(openCodeTitlePrompt))
	}
	msgs := []map[string]any{{"role": "user", "content": openCodeTitlePrompt}}
	if !isLightweightTitleRequest(msgs) {
		t.Fatalf("OpenCode title prompt (%d bytes) not detected", len(openCodeTitlePrompt))
	}
}

func TestLightweightTitleRequestNoFalsePositives(t *testing.T) {
	cases := []string{
		"Which discount ladder is better for a Nigerian SaaS? A: 10/15/25 B: 10/15/20",
		"Review this change. TASK: retry three times and return the last error.",
		"Add a title field to the user struct and write a title case helper for it.",
		strings.Repeat("x", 5000),
		"",
	}
	for _, c := range cases {
		msgs := []map[string]any{{"role": "user", "content": c}}
		if isLightweightTitleRequest(msgs) {
			t.Fatalf("false positive on normal prompt %q", c[:min(60, len(c))])
		}
	}
}

func TestLightweightTitleRequestLegacyPatterns(t *testing.T) {
	cases := []string{
		"Generate a concise title for this conversation.",
		"Write a short title for this chat.",
		"Summarize this conversation in a short title.",
	}
	for _, c := range cases {
		msgs := []map[string]any{{"role": "user", "content": c}}
		if !isLightweightTitleRequest(msgs) {
			t.Fatalf("legacy pattern regressed: %q", c)
		}
	}
}
