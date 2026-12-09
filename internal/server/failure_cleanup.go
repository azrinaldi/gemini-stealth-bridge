package server

// discardableFailure reports whether a failed request's conversation is worth
// deleting. Each of these means the upstream turn produced nothing usable, so
// the conversation holds only an error or a substituted answer the client never
// saw.
func discardableFailure(errCode string) bool {
	switch errCode {
	case "upstream_error_reply",
		"model_substitution",
		"upstream_stalled",
		"upstream_timeout",
		"upstream_transient",
		"upstream_degraded",
		"empty_upstream_response",
		"incomplete_upstream_response":
		return true
	}
	return false
}
