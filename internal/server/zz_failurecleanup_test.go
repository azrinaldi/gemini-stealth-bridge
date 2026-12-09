package server

import "testing"

func TestDiscardableFailure(t *testing.T) {
	for _, c := range []string{
		"upstream_error_reply", "model_substitution", "upstream_stalled",
		"upstream_timeout", "upstream_transient", "upstream_degraded",
		"empty_upstream_response", "incomplete_upstream_response",
	} {
		if !discardableFailure(c) {
			t.Fatalf("%q should be discardable", c)
		}
	}
	for _, c := range []string{"", "invalid_request_error", "upstream_auth_error", "tool_call_error"} {
		if discardableFailure(c) {
			t.Fatalf("%q must not be discardable", c)
		}
	}
}
