package server

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/gemini"
)

// hasSubCooldown reports whether a synthetic per-model cooldown bucket exists.
func hasSubCooldown(a *AccountState, model string) bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	id := "sub:" + strings.ToLower(strings.TrimSpace(model))
	for _, q := range a.Quota {
		if q.ID == id {
			return true
		}
	}
	return false
}

func substitutingClient(calls *int32, substituteFirstN int32) *mockUpstream {
	return &mockUpstream{
		streamFn: func(ctx context.Context, prompt string, opts gemini.StreamOptions, onFrame func(update *gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
			n := atomic.AddInt32(calls, 1)
			ansID, text := testModel.ModelID, "correct answer"
			if n <= substituteFirstN {
				ansID, text = lowerModelID, "wrong model answer"
			}
			if err := onFrame(&gemini.LineParseResult{
				CID: "synthetic-cid", RID: "synthetic-rid", AnsweredModelID: ansID,
				Frames: []gemini.Frame{makeFrame(text, "", true, ansID)},
			}); err != nil {
				return nil, err
			}
			return &gemini.StreamResponse{Status: 200, CID: "synthetic-cid", RID: "synthetic-rid"}, nil
		},
	}
}

// One transient substitution, resolved by the retry, must leave no cooldown
// behind: the old code armed it at detection time, so a blip that the very next
// call fixed still locked the model out for a minute and escalated on repeats.
func TestSubstitutionRetryLeavesNoCooldown(t *testing.T) {
	var calls int32
	srv, acct := newTestHarness(false, false)
	c := srv.cfgSnapshot()
	c.RejectDowngrade = true
	c.MaxAttempts = 3
	c.MaxUpstreamAttempts = 3
	c.SubstitutionRetryDelay = time.Nanosecond
	srv.cfgPtr.Store(&c)

	rec := runChat(t, srv, acct, substitutingClient(&calls, 1), nil)

	if got := atomic.LoadInt32(&calls); got < 2 {
		t.Fatalf("expected a retry, upstream called %d time(s)", got)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 after a resolved substitution, got %d: %s", rec.Code, rec.Body.String())
	}
	if hasSubCooldown(acct, testModel.ModelName) {
		t.Fatal("a resolved substitution must not arm a model cooldown")
	}
}

// When every attempt substitutes, the request fails and the cooldown is armed
// exactly then — so the next call fails fast instead of hammering upstream.
func TestPersistentSubstitutionArmsCooldownAtFailure(t *testing.T) {
	var calls int32
	srv, acct := newTestHarness(false, false)
	c := srv.cfgSnapshot()
	c.RejectDowngrade = true
	c.MaxAttempts = 2
	c.MaxUpstreamAttempts = 2
	c.SubstitutionRetryDelay = time.Nanosecond
	srv.cfgPtr.Store(&c)

	rec := runChat(t, srv, acct, substitutingClient(&calls, 99), nil)

	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "wrong model answer") {
		t.Fatal("downgraded text leaked to the client")
	}
	if !hasSubCooldown(acct, testModel.ModelName) {
		t.Fatal("a persistent substitution must arm a cooldown once retries are exhausted")
	}
}
