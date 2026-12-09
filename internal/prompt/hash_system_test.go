package prompt

import "testing"

// Clients re-send the whole prompt on every request, and many refresh part of
// the system message per turn (clock, working directory, git status, a step
// counter). If that text is hashed, every prefix hash changes and the cached
// continuation can never match, so each turn opens a new upstream conversation.
func TestHistoryHasherIgnoresSystemText(t *testing.T) {
	user := map[string]any{"role": "user", "content": "first question"}
	turn2 := map[string]any{"role": "user", "content": "second question"}

	sysA := map[string]any{"role": "system", "content": "You are a coding agent.\nstep: 1"}
	sysB := map[string]any{"role": "system", "content": "You are a coding agent.\nstep: 2\ncwd: /tmp/x"}

	hA := NewHistoryHasher([]map[string]any{sysA, user}, nil, nil)
	hB := NewHistoryHasher([]map[string]any{sysB, user}, nil, nil)

	if hA.Len() != hB.Len() {
		t.Fatalf("length differs: %d vs %d", hA.Len(), hB.Len())
	}
	for split := 2; split <= hA.Len(); split++ {
		if a, b := hA.HashPrefix("acct", "model", split), hB.HashPrefix("acct", "model", split); a != b {
			t.Fatalf("split %d: system text changed the hash (%s vs %s)", split, a[:12], b[:12])
		}
	}

	// Appending a turn must still yield a different prefix hash, or a growing
	// conversation would keep matching the shorter prefix forever.
	hC := NewHistoryHasher([]map[string]any{sysA, user, turn2}, nil, nil)
	if hC.HashPrefix("acct", "model", 3) == hC.HashPrefix("acct", "model", 2) {
		t.Fatal("appending a turn must produce a different prefix hash")
	}
}

// Different conversations must not collapse together just because the system
// message is ignored.
func TestHistoryHasherDistinguishesFirstUserTurn(t *testing.T) {
	sys := map[string]any{"role": "system", "content": "same instructions"}
	hA := NewHistoryHasher([]map[string]any{sys, {"role": "user", "content": "alpha"}}, nil, nil)
	hB := NewHistoryHasher([]map[string]any{sys, {"role": "user", "content": "beta"}}, nil, nil)
	if hA.HashPrefix("acct", "model", 2) == hB.HashPrefix("acct", "model", 2) {
		t.Fatal("distinct first turns collided")
	}
}
