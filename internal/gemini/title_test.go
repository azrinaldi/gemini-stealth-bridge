package gemini

import "testing"

func TestDeriveConversationTitle(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"plain", "Which discount ladder is better for a Nigerian SaaS?", "Which discount ladder is better for a Nigerian SaaS"},
		{"leading file mention", "@src/billing.ts explain why the proration is off", "explain why the proration is off"},
		{"markdown emphasis", "**Fix** the `retry` loop", "Fix the `retry` loop"},
		{"collapses whitespace", "  \n\t Why   is   this   slow  ", "Why is this slow"},
		{"strips heading marker", "> what does this do", "what does this do"},
		{"trims trailing punctuation", "Add a retry:", "Add a retry"},
		{"empty", "   \n  ", ""},
		{"code fence only", "```go\nfunc main() {}\n```", ""},
		{"long cuts on word boundary", "Implement the quarterly and semi-annual discount ladder matrix for Nigerian retailers with proration", "Implement the quarterly and semi-annual discount ladder"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := DeriveConversationTitle(c.in); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestDeriveConversationTitleRespectsLimit(t *testing.T) {
	long := ""
	for i := 0; i < 40; i++ {
		long += "word "
	}
	got := DeriveConversationTitle(long)
	if len([]rune(got)) > 60 {
		t.Fatalf("title is %d runes, want <= 60: %q", len([]rune(got)), got)
	}
}
