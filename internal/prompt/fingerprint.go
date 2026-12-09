package prompt

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/toolbridge"
)

// Fingerprint describes a request's history the same way HistoryHasher does,
// but per message, so two adjacent requests can be compared and the first
// message that changed identified by index.
//
// It returns one short digest per message plus a digest of the tool footer.
// Nothing but digests and text lengths leave this function, so it is safe to
// log: prompts and tool output are not reproduced.
func Fingerprint(messages []map[string]any, tools any, toolChoice any) (digests []string, toolsDigest string) {
	digests = make([]string, 0, len(messages))
	for _, m := range messages {
		b, _ := json.Marshal(normalizeMessageForHash(m))
		sum := sha256.Sum256(b)
		digests = append(digests, hex.EncodeToString(sum[:4]))
	}
	if tools != nil || toolChoice != nil {
		tb, _ := json.Marshal(toolbridge.StripServerInjectedTools(tools))
		cb, _ := json.Marshal(toolChoice)
		sum := sha256.Sum256(append(append(tb, cb...), ']'))
		toolsDigest = hex.EncodeToString(sum[:4])
	}
	return digests, toolsDigest
}

// MessageShapes returns "role:length" for each message, for the same log line.
func MessageShapes(messages []map[string]any) []string {
	out := make([]string, 0, len(messages))
	for _, m := range messages {
		if m == nil {
			out = append(out, "nil:0")
			continue
		}
		role, _ := m["role"].(string)
		if role == "" {
			role = "?"
		}
		n := 0
		switch c := m["content"].(type) {
		case string:
			n = len(c)
		case []any:
			n = len(c)
		}
		out = append(out, role+":"+itoa(n))
	}
	return out
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

// ToolNames lists the tool names in a request, sorted, for diagnostics. Names
// only: descriptions and schemas are never logged.
func ToolNames(tools any) []string {
	arr, ok := tools.([]any)
	if !ok {
		return nil
	}
	names := make([]string, 0, len(arr))
	for _, tAny := range arr {
		t, _ := tAny.(map[string]any)
		if t == nil {
			continue
		}
		name := ""
		if fn, ok := t["function"].(map[string]any); ok {
			name, _ = fn["name"].(string)
		}
		if name == "" {
			name, _ = t["name"].(string)
		}
		if name != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}
