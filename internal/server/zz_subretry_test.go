package server

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/gemini"
)

// A substitution — upstream answering with a different model than requested —
// is usually a capacity blip. gsb used to fail the request immediately unless
// another account could take it, which meant a single-account deployment
// aborted on one transient blip even though the next call is normally served
// correctly. One more attempt on the same account must be made first.
func TestSubstitutionRetriedOnSameAccount(t *testing.T) {
	var calls int32
	downgradeOnce := &mockUpstream{
		streamFn: func(ctx context.Context, prompt string, opts gemini.StreamOptions, onFrame func(update *gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
			n := atomic.AddInt32(&calls, 1)
			ansID := lowerModelID
			text := "wrong model answer"
			if n > 1 {
				ansID = testModel.ModelID
				text = "correct answer"
			}
			if err := onFrame(&gemini.LineParseResult{
				CID:             "synthetic-cid",
				RID:             "synthetic-rid",
				AnsweredModelID: ansID,
				Frames:          []gemini.Frame{makeFrame(text, "", true, ansID)},
			}); err != nil {
				return nil, err
			}
			return &gemini.StreamResponse{Status: 200, CID: "synthetic-cid", RID: "synthetic-rid"}, nil
		},
	}

	srv, acct := newTestHarness(false, false)
	c1 := srv.cfgSnapshot()
	c1.RejectDowngrade = true
	c1.MaxAttempts = 3
	c1.MaxUpstreamAttempts = 3
	c1.SubstitutionRetryDelay = 1 // 1ns: keep the test fast, retry still happens
	srv.cfgPtr.Store(&c1)

	rec := runChat(t, srv, acct, downgradeOnce, nil)

	if got := atomic.LoadInt32(&calls); got < 2 {
		t.Fatalf("upstream called %d time(s); expected a same-account retry", got)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 after retry, got %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "correct answer") {
		t.Fatalf("expected the retried answer, got %s", rec.Body.String())
	}
}

// With the retry disabled the old behaviour must remain: a visible failure and
// no downgraded text handed to the client.
func TestSubstitutionStillFailsWhenRetryDisabled(t *testing.T) {
	var calls int32
	alwaysDowngrade := &mockUpstream{
		streamFn: func(ctx context.Context, prompt string, opts gemini.StreamOptions, onFrame func(update *gemini.LineParseResult) error) (*gemini.StreamResponse, error) {
			atomic.AddInt32(&calls, 1)
			if err := onFrame(&gemini.LineParseResult{
				CID:             "synthetic-cid",
				RID:             "synthetic-rid",
				AnsweredModelID: lowerModelID,
				Frames:          []gemini.Frame{makeFrame("wrong model answer", "", true, lowerModelID)},
			}); err != nil {
				return nil, err
			}
			return &gemini.StreamResponse{Status: 200, CID: "synthetic-cid", RID: "synthetic-rid"}, nil
		},
	}

	srv, acct := newTestHarness(false, false)
	c2 := srv.cfgSnapshot()
	c2.RejectDowngrade = true
	c2.MaxAttempts = 3
	c2.MaxUpstreamAttempts = 3
	c2.SubstitutionRetryDelay = 0 // disabled
	srv.cfgPtr.Store(&c2)

	rec := runChat(t, srv, acct, alwaysDowngrade, nil)
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("upstream called %d time(s); retry should be disabled", got)
	}
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429, got %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "wrong model answer") {
		t.Fatal("downgraded text leaked to the client")
	}
}
