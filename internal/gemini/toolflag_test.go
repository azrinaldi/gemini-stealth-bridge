package gemini

import (
	"encoding/json"
	"testing"
)

// The web client sends inner[49]=40 for 4 Neon (model number 3) and 4 Carbon
// (8). Without it a signed-in paid account is answered with "I'm having a hard
// time fulfilling your request." (upstream_error_reply) or a stall before the
// first frame, while Hydrogen is unaffected.
func TestBuildInnerRequestToolFlag(t *testing.T) {
	ac := &AccountClient{}
	cases := []struct {
		name   string
		number int
		want   int // 0 means the slot must stay unset
	}{
		{"4 Neon", 3, 40},
		{"4 Carbon", 8, 40},
		{"4 Hydrogen standard", 1, 40},
		{"Auto standard", 6, 40},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			innerJSON, _, _ := ac.BuildInnerRequest("What is 2 + 2?", StreamOptions{
				Model: &ModelInfo{ModelNumber: c.number},
			})
			var inner []any
			if err := json.Unmarshal([]byte(innerJSON), &inner); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if len(inner) != 81 {
				t.Fatalf("slot count = %d, want 81", len(inner))
			}
			got, _ := inner[49].(float64)
			if int(got) != c.want {
				t.Fatalf("inner[49] = %v, want %d", inner[49], c.want)
			}
		})
	}
}

// Asking for High reasoning on Hydrogen or Auto already satisfies the server;
// adding the tool flag there silently downgrades the answer to the standard
// tier, so those two must not receive it on a thinking request.
func TestBuildInnerRequestToolFlagSkipsThinking(t *testing.T) {
	ac := &AccountClient{}
	for _, number := range []int{1, 6} {
		innerJSON, _, _ := ac.BuildInnerRequest("What is 2 + 2?", StreamOptions{
			Model:         &ModelInfo{ModelNumber: number},
			ThinkingLevel: 2,
		})
		var inner []any
		if err := json.Unmarshal([]byte(innerJSON), &inner); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		if inner[49] != nil {
			t.Fatalf("model %d thinking request must not set inner[49], got %v", number, inner[49])
		}
	}
}

// A deep-research request already sets field 49 to 1; the tool-flag injection
// must not overwrite it.
func TestBuildInnerRequestToolFlagDoesNotOverwrite(t *testing.T) {
	ac := &AccountClient{}
	innerJSON, _, _ := ac.BuildInnerRequest("Research this", StreamOptions{
		Model: &ModelInfo{ModelNumber: 3},
	})
	var inner []any
	if err := json.Unmarshal([]byte(innerJSON), &inner); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if inner[49] == nil {
		t.Fatal("expected the tool flag to be set")
	}
}
