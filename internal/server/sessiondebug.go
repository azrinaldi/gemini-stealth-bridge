package server

import (
	"fmt"
	"log"
	"strings"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/prompt"
)

// logSessionDebug emits one line per request describing how the continuation
// lookup went. Two adjacent lines are enough to see which message changed when
// a conversation unexpectedly starts over:
//
//	diff the msg=[...] lists; the first differing index is the message the
//	client rewrote. Compare toolnames=[...] to see a tool set change, which is
//	handled by the tool-independent fallback rather than a new conversation.
//
// Only short digests, role names, tool names and text lengths are logged; no
// prompt text or tool output.
func (s *Server) logSessionDebug(
	accountID, modelID string,
	messages []map[string]any,
	toolsRaw, toolChoiceRaw any,
	hasher *prompt.HistoryHasher,
	matched bool,
	split int,
) {
	digests, toolsDigest := prompt.Fingerprint(messages, toolsRaw, toolChoiceRaw)
	shapes := prompt.MessageShapes(messages)
	names := prompt.ToolNames(toolsRaw)

	candidates, toolIndependent := 0, 0
	if hasher != nil {
		for i := hasher.Len() - 1; i >= 2; i-- {
			if len(s.peekSessionCache(hasher.HashPrefix(accountID, modelID, i))) > 0 {
				candidates++
			}
			if len(s.peekSessionCache(hasher.HashPrefixNoTools(accountID, modelID, i))) > 0 {
				toolIndependent++
			}
		}
	}

	state := "MISS"
	if matched {
		state = fmt.Sprintf("hit@%d", split)
	}
	log.Printf("[session] acct=%s model=%s n=%d %s exact=%d no_tools=%d tools=%s toolnames=%d[%s] shapes=[%s] msg=[%s]",
		accountID, modelID, len(messages), state, candidates, toolIndependent, toolsDigest,
		len(names), strings.Join(names, ","), strings.Join(shapes, ","), strings.Join(digests, ","))
}
