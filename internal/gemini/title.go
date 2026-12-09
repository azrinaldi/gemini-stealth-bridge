package gemini

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/transport"
)

// RenameConversation sets the title of an existing Gemini conversation with the
// MUAZcd (UPDATE_CONVERSATION) batchexecute RPC.
//
// The web app titles a conversation from its first message, and that message is
// the flattened prompt: the caller's system instructions followed by the user's
// turn. The result is a sidebar full of entries named "You are an AI agent...".
// Setting the title from the user's own words avoids a second model call and
// keeps the name stable.
//
// The payload shape is [null, [["title"]], [cid, title]]; the field list in the
// middle names the attribute being written and is not optional.
func (ac *AccountClient) RenameConversation(ctx context.Context, cid, title string) error {
	cid = strings.TrimSpace(cid)
	title = strings.TrimSpace(title)
	if cid == "" || title == "" {
		return nil
	}
	if len([]rune(title)) > maxConversationTitle {
		title = string([]rune(title)[:maxConversationTitle])
	}

	sess, err := ac.acquireSession(ctx)
	if err != nil {
		return err
	}
	ac.mu.RLock()
	at := ac.at
	bl := ac.bl
	fSid := ac.fSid
	cookie := ac.cookieHeader
	lang := ac.locale
	authUser := ac.authUser
	ac.mu.RUnlock()
	if lang == "" {
		lang = "en"
	}

	payloadBytes, _ := json.Marshal([]any{nil, [][]string{{"title"}}, []any{cid, title}})
	freqBytes, _ := json.Marshal([][][]any{{{"MUAZcd", string(payloadBytes), nil, "generic"}}})

	q := url.Values{}
	q.Set("rpcids", "MUAZcd")
	sourcePath := "/app"
	if authUser > 0 {
		sourcePath = "/u/" + strconv.Itoa(authUser) + "/app"
	}
	q.Set("source-path", sourcePath)
	if authUser > 0 {
		q.Set("authuser", strconv.Itoa(authUser))
	}
	if bl != "" {
		q.Set("bl", bl)
	}
	if fSid != "" {
		q.Set("f.sid", fSid)
	}
	q.Set("hl", lang)
	q.Set("_reqid", strconv.FormatInt(ac.nextReqID(), 10))
	q.Set("rt", "c")

	form := url.Values{}
	form.Set("at", at)
	form.Set("f.req", string(freqBytes))
	_, err = sess.Client.Do(ctx, transport.RequestOptions{
		Method: "POST",
		URL:    Origin + "/_/BardChatUi/data/batchexecute?" + q.Encode(),
		Kind:   transport.ReqKindCORS,
		Headers: map[string]string{
			"content-type":  "application/x-www-form-urlencoded;charset=utf-8",
			"x-same-domain": "1",
			"cookie":        cookie,
		},
		Body:    []byte(form.Encode()),
		Timeout: 15 * time.Second,
	})
	return err
}

// RenameConversationAsync fires the rename without blocking the response.
//
// The delay matters. The web app titles a new conversation asynchronously, and
// it can land a second or two after the answer does — after our rename. Waiting
// first means our title is the last write and therefore the one that sticks.
func (ac *AccountClient) RenameConversationAsync(cid, title string) {
	if strings.TrimSpace(cid) == "" || strings.TrimSpace(title) == "" {
		return
	}
	go func() {
		time.Sleep(renameAfter)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = ac.RenameConversation(ctx, cid, title)
	}()
}

// renameAfter is how long to let the upstream titler finish before overwriting
// it. Measured empirically: the automatic title appears 2-4s after the reply.
const renameAfter = 8 * time.Second

// maxConversationTitle bounds the title sent upstream. The web UI wraps long
// names, so this is a readability limit rather than a hard protocol one.
const maxConversationTitle = 120

// DeriveConversationTitle builds a conversation title from the user's first
// turn. It is deliberately mechanical: collapse whitespace, drop leading file
// mentions and Markdown emphasis, then cut on a word boundary. No model call,
// so it costs nothing and cannot drift.
func DeriveConversationTitle(text string) string {
	s := strings.TrimSpace(text)
	if s == "" {
		return ""
	}
	// Fenced blocks and inline code carry no useful title text.
	if i := strings.Index(s, "```"); i >= 0 {
		s = s[:i]
	}
	fields := strings.Fields(s)
	for len(fields) > 0 {
		f := fields[0]
		// Leading @path references and markdown decorations.
		if strings.HasPrefix(f, "@") || strings.HasPrefix(f, "#") || strings.HasPrefix(f, ">") {
			fields = fields[1:]
			continue
		}
		break
	}
	s = strings.Join(fields, " ")
	// Drop markdown emphasis markers; they survive the outer trim when they sit
	// mid-string, as in "**Fix** the loop".
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	s = strings.Trim(s, " \t\n\r`*_~\"'")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}

	const limit = 60
	r := []rune(s)
	if len(r) <= limit {
		return strings.TrimRight(s, " .,;:-?!")
	}
	cut := string(r[:limit])
	if i := strings.LastIndexAny(cut, " "); i > limit/2 {
		cut = cut[:i]
	}
	return strings.TrimRight(strings.TrimSpace(cut), " .,;:-?!")
}
