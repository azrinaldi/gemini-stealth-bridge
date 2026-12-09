package gemini

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/azrinaldi/gemini-stealth-bridge/internal/transport"
	"github.com/google/uuid"
)

var videoPromptHintRe = regexp.MustCompile(`(?i)\b(video|videos|veo|mp4|clip|clips|animasi|animation|footage)\b`)

// PromptRequestsVideo reports whether prompt likely asks Gemini Web to generate a video.
func PromptRequestsVideo(prompt string) bool {
	return videoPromptHintRe.MatchString(prompt)
}

// UploadedFile represents the [[uploadPath], safeName] tuple expected in inner[0][3].
type UploadedFile struct {
	Path     string
	Filename string
}

// StreamOptions configures a StreamGenerate request.
type StreamOptions struct {
	Model           *ModelInfo
	ThinkingLevel   int
	Temporary       bool
	Language        string
	Metadata        []any // 10-element [cid, rid, rcid, null, null, null, null, null, null, contextToken]
	Files           []UploadedFile
	DisableTools    bool
	HasTools        bool
	ProtocolMode    string // "bridge" | "web"
	PersonalContext string // "auto" | "off" | "on"
	FreshSocket     bool
	// NoFrameTimeout bounds the wait for a candidate with content or a final
	// status after HTTP 200 headers. New activity can extend the wait; repeated
	// activity, empty candidates, and keepalive envelopes cannot.
	NoFrameTimeout time.Duration
}

// defaultNoFrameTimeout bounds a StreamGenerate that never yields a candidate
// frame. It is deliberately shorter than the transport stall timeout: a stream
// answering with keepalive envelopes is not slow, it is dead, and holding the
// caller until the transport gives up costs the whole request.
const defaultNoFrameTimeout = 180 * time.Second

// modelToolFlags maps a Gemini web model number to the value the web client
// puts in inner[49]. 1 = 4 Hydrogen, 3 = 4 Neon, 6 = Auto, 8 = 4 Carbon.
// On a signed-in PAID account the server expects 40 alongside a per-prompt
// botguard token we cannot compute; without it Neon and Carbon answer with
// "I'm having a hard time fulfilling your request." and Hydrogen/Auto stall for
// 30-60s before failing. Hydrogen and Auto only need it on the standard tier:
// asking for High reasoning already satisfies the server, and adding 40 there
// silently downgrades the reply to the standard tier.
var modelToolFlags = map[int]int{1: 40, 3: 40, 6: 40, 8: 40}

// modelToolFlagStandardOnly lists the models whose flag must not be sent on a
// thinking request, for the reason above.
var modelToolFlagStandardOnly = map[int]bool{1: true, 6: true}

// StreamResponse captures the final HTTP status, headers, and conversation state from StreamGenerateLive.
type StreamResponse struct {
	Status           int
	Headers          map[string]string
	Empty            bool
	CID              string
	RID              string
	Body             string
	GroundingSources []GroundingSource
	BootstrapMs      int64
	UpstreamTTFBMs   int64
	FirstFrameMs     int64
	GenWindowMs      int64
	FrameCount       int
}

// UploadFile uploads a binary file or image to Google's content-push service
// (with fallback to 2-step Scotrup resumable upload) and returns an UploadedFile.
func (ac *AccountClient) UploadFile(ctx context.Context, data []byte, filename, contentType string) (UploadedFile, error) {
	if len(data) == 0 {
		return UploadedFile{}, transport.NewUpstreamError("uploadFile requires a non-empty Buffer", 400, "invalid_request_error", nil, nil)
	}
	sess, err := ac.acquireSession(ctx)
	if err != nil {
		return UploadedFile{}, err
	}
	var uploaded UploadedFile
	err = sess.Lease(ctx, func(_ string) error {
		var uErr error
		uploaded, uErr = ac.uploadFileLocked(ctx, sess.Client, data, filename, contentType)
		return uErr
	})
	return uploaded, err
}

func (ac *AccountClient) uploadFileLocked(ctx context.Context, sc *transport.StealthClient, data []byte, filename, contentType string) (UploadedFile, error) {
	if filename == "" {
		filename = "image.png"
	}
	safeName := strings.Map(func(r rune) rune {
		if r == '"' || r == '\r' || r == '\n' {
			return '_'
		}
		return r
	}, filename)
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	ac.mu.RLock()
	pushID := ac.pushID
	pctx := ac.pctx
	cookie := ac.cookieHeader
	startGen := ac.cookieGen.Load()
	ac.mu.RUnlock()
	if pushID == "" {
		pushID = defaultPushID
	}

	var randHex [8]byte
	_, _ = rand.Read(randHex[:])
	boundary := "----GeminiBridgeUpload" + hex.EncodeToString(randHex[:])

	var body bytes.Buffer
	fmt.Fprintf(&body, "--%s\r\nContent-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\nContent-Type: %s\r\n\r\n", boundary, safeName, contentType)
	body.Write(data)
	fmt.Fprintf(&body, "\r\n--%s--\r\n", boundary)

	res, err := sc.Do(ctx, transport.RequestOptions{
		Method: "POST",
		URL:    "https://content-push.googleapis.com/upload",
		Kind:   transport.ReqKindCORS,
		Headers: map[string]string{
			"cookie":         cookie,
			"origin":         Origin,
			"referer":        Origin + "/",
			"sec-fetch-site": "cross-site",
			"x-tenant-id":    defaultTenant,
			"push-id":        pushID,
			"content-type":   "multipart/form-data; boundary=" + boundary,
		},
		Body:    body.Bytes(),
		Timeout: 60 * time.Second,
	})
	if err == nil {
		ac.absorbAndPersistCookiesWithGen(res.SetCookies, startGen, true)
		trimmed := strings.TrimSpace(res.Body)
		if res.Status == 200 && strings.HasPrefix(trimmed, "/") {
			return UploadedFile{Path: trimmed, Filename: safeName}, nil
		}
	}

	// Fallback path: 2-step Scotrup resumable upload via push.clients6.google.com/upload/
	ac.mu.RLock()
	cookie = ac.cookieHeader
	startGen = ac.cookieGen.Load()
	ac.mu.RUnlock()
	initHeaders := map[string]string{
		"cookie":                              cookie,
		"origin":                              Origin,
		"referer":                             Origin + "/",
		"sec-fetch-site":                      "same-site",
		"x-tenant-id":                         defaultTenant,
		"push-id":                             pushID,
		"x-goog-upload-command":               "start",
		"x-goog-upload-protocol":              "resumable",
		"x-goog-upload-header-content-length": strconv.Itoa(len(data)),
		"content-type":                        "application/x-www-form-urlencoded;charset=UTF-8",
	}
	if pctx != "" {
		initHeaders["x-client-pctx"] = pctx
	}
	initRes, initErr := sc.Do(ctx, transport.RequestOptions{
		Method:  "POST",
		URL:     "https://push.clients6.google.com/upload/",
		Kind:    transport.ReqKindCORS,
		Headers: initHeaders,
		Body:    []byte("File name: " + safeName),
		Timeout: 30 * time.Second,
	})
	if initErr == nil {
		ac.absorbAndPersistCookiesWithGen(initRes.SetCookies, startGen, true)
		uploadURL := initRes.Headers["x-goog-upload-url"]
		if initRes.Status == 200 && uploadURL != "" {
			ac.mu.RLock()
			cookie = ac.cookieHeader
			startGen = ac.cookieGen.Load()
			ac.mu.RUnlock()
			putHeaders := map[string]string{
				"cookie":                cookie,
				"origin":                Origin,
				"referer":               Origin + "/",
				"sec-fetch-site":        "same-site",
				"x-tenant-id":           defaultTenant,
				"push-id":               pushID,
				"x-goog-upload-command": "upload, finalize",
				"x-goog-upload-offset":  "0",
				"content-type":          "application/x-www-form-urlencoded;charset=UTF-8",
			}
			if pctx != "" {
				putHeaders["x-client-pctx"] = pctx
			}
			putRes, putErr := sc.Do(ctx, transport.RequestOptions{
				Method:  "POST",
				URL:     uploadURL,
				Kind:    transport.ReqKindCORS,
				Headers: putHeaders,
				Body:    data,
				Timeout: 60 * time.Second,
			})
			if putErr == nil {
				ac.absorbAndPersistCookiesWithGen(putRes.SetCookies, startGen, true)
				trimmed := strings.TrimSpace(putRes.Body)
				if putRes.Status == 200 && strings.HasPrefix(trimmed, "/") {
					return UploadedFile{Path: trimmed, Filename: safeName}, nil
				}
			}
		}
	}

	if err != nil {
		return UploadedFile{}, err
	}
	status := 502
	code := "upstream_upload_error"
	if res.Status == 401 || res.Status == 403 {
		status = 401
		code = "upstream_auth_error"
	}
	return UploadedFile{}, transport.NewUpstreamError(
		fmt.Sprintf("file upload failed with HTTP %d", res.Status),
		status,
		code,
		res.Headers,
		nil,
	)
}

// temporaryFlagUsed reports whether BuildInnerRequest sets the temporary
// conversation flag (inner[45]). Upstream does not persist temporary
// conversations, so an async media conversation created this way cannot be
// polled: the stream must retry without the flag. Deriving the answer from the
// same predicate that builds the request keeps the retry from drifting out of
// sync with the wire payload.
func temporaryFlagUsed(opts StreamOptions, prompt string) bool {
	if !opts.Temporary {
		return false
	}
	if opts.DisableTools {
		return true
	}
	if opts.HasTools {
		return true
	}
	return !PromptRequestsVideo(prompt)
}

// BuildInnerRequest constructs the 81-slot StreamGenerate inner payload, uuid,
// and x-goog-ext-525001261-jspb header value matching gemini-web.js.
func (ac *AccountClient) BuildInnerRequest(prompt string, opts StreamOptions) (innerJSON string, uuidVal string, modelHeader string) {
	ac.mu.RLock()
	fSid := ac.fSid
	defLang := ac.locale
	defProto := ac.protocolMode
	ac.mu.RUnlock()

	lang := opts.Language
	if lang == "" {
		lang = defLang
	}
	if lang == "" {
		lang = "en"
	}
	protoMode := opts.ProtocolMode
	if protoMode == "" {
		protoMode = defProto
	}
	meta := opts.Metadata
	if len(meta) == 0 {
		meta = []any{"", "", "", nil, nil, nil, nil, nil, nil, ""}
	}

	var filesSlot any
	if len(opts.Files) > 0 {
		fArr := make([]any, 0, len(opts.Files))
		for _, f := range opts.Files {
			fArr = append(fArr, []any{[]string{f.Path}, f.Filename})
		}
		filesSlot = fArr
	}

	inner := make([]any, 81)
	inner[0] = []any{prompt, 0, nil, filesSlot, nil, nil, 0}
	inner[1] = []string{lang}
	inner[2] = meta
	inner[6] = []int{1}
	inner[7] = 1  // enable_token_streaming
	inner[10] = 1 // request_source
	isPureWeb := strings.EqualFold(protoMode, "web") && !opts.HasTools && !opts.DisableTools
	if opts.DisableTools {
		inner[11] = 1 // disable_tools (only when explicitly requested; never set on HasTools because upstream injects <prohibit_tool_calling>)
	} else {
		inner[11] = 0
	}
	inner[17] = [][]int{{0}}
	inner[18] = 0
	inner[27] = 1 // return_request_routing_early
	inner[30] = []int{4}
	inner[41] = []int{1}
	if temporaryFlagUsed(opts, prompt) {
		inner[45] = 1
	}
	inner[53] = 0
	inner[61] = []any{}
	switch strings.ToLower(strings.TrimSpace(opts.PersonalContext)) {
	case "on":
		inner[67] = 0
		inner[68] = 0
	case "off":
		inner[67] = 1
		inner[68] = 1
	default:
		if isPureWeb {
			inner[67] = 0
			inner[68] = 0
		} else {
			inner[67] = 1 // is_personal_context_disabled
			inner[68] = 1
		}
	}
	if len(meta) >= 10 {
		cid, _ := meta[0].(string)
		ctxTok, _ := meta[9].(string)
		if cid != "" && ctxTok != "" {
			inner[71] = []any{cid, nil, nil, nil, nil, nil, nil, ctxTok}
		}
	}
	inner[79] = 1
	thinkLvl := opts.ThinkingLevel
	if thinkLvl <= 0 {
		thinkLvl = 1
	}
	inner[80] = thinkLvl

	uuidVal = strings.ToUpper(uuid.NewString())
	inner[59] = uuidVal

	if opts.Model != nil {
		if opts.Model.ModelNumber > 0 {
			inner[79] = opts.Model.ModelNumber
		}
		modelHeader = BuildModelHeader(*opts.Model, thinkLvl, fSid)
	}

	// Field 49 carries the web app's tool flag. For 4 Neon (model number 3) and
	// 4 Carbon (8) the web client sends 40 alongside a per-prompt botguard token
	// we cannot compute, so without it a signed-in paid account gets
	// "I'm having a hard time fulfilling your request." (upstream_error_reply)
	// or a stall before the first frame, while Hydrogen is unaffected.
	// Same workaround as gemini-web2api-go and HanaokaYuzu/Gemini-API#385.
	// Trade-off: it pins these two models to the standard tier, so a request
	// that asked for High reasoning is served without it.
	if num, ok := inner[79].(int); ok {
		if flag, ok := modelToolFlags[num]; ok && inner[49] == nil {
			if !modelToolFlagStandardOnly[num] || thinkLvl <= 1 {
				inner[49] = flag
			}
		}
	}

	b, _ := json.Marshal(inner)
	return string(b), uuidVal, modelHeader
}

// StreamGenerateLive executes a live StreamGenerate request over the account's
// multiplexed HTTP/2 session, invoking onFrame as lines arrive.
func (ac *AccountClient) StreamGenerateLive(
	ctx context.Context,
	prompt string,
	opts StreamOptions,
	onFrame func(update *LineParseResult) error,
) (*StreamResponse, error) {
	sess, err := ac.acquireSession(ctx)
	if err != nil {
		return nil, err
	}

	var result *StreamResponse
	err = sess.RunStream(ctx, func(leasedCookie string) error {
		var runErr error
		result, runErr = ac.streamGenerateLocked(ctx, sess.Client, leasedCookie, prompt, opts, onFrame)
		return runErr
	})
	return result, err
}

func (ac *AccountClient) streamGenerateLocked(
	ctx context.Context,
	sc *transport.StealthClient,
	leasedCookie string,
	prompt string,
	opts StreamOptions,
	onFrame func(update *LineParseResult) error,
) (*StreamResponse, error) {
	bootStart := time.Now()
	if err := ac.ensureBootstrapped(ctx, sc); err != nil {
		return nil, err
	}
	bootstrapMs := time.Since(bootStart).Milliseconds()

	innerJSON, uuidVal, modelHeader := ac.BuildInnerRequest(prompt, opts)

	ac.mu.RLock()
	startGen := ac.cookieGen.Load()
	at := ac.at
	bl := ac.bl
	fSid := ac.fSid
	cookie := ac.cookieHeader
	defLang := ac.locale
	authUser := ac.authUser
	ac.mu.RUnlock()
	if cookie == "" && leasedCookie != "" {
		cookie = leasedCookie
	}

	lang := opts.Language
	if lang == "" {
		lang = defLang
	}
	if lang == "" {
		lang = "en"
	}
	q := url.Values{}
	q.Set("hl", lang)
	q.Set("_reqid", strconv.FormatInt(ac.nextReqID(), 10))
	if authUser > 0 {
		q.Set("authuser", strconv.Itoa(authUser))
	}
	if bl != "" {
		q.Set("bl", bl)
	}
	if fSid != "" {
		q.Set("f.sid", fSid)
	}

	freqBytes, _ := json.Marshal([]any{nil, innerJSON})
	form := url.Values{}
	form.Set("at", at)
	form.Set("f.req", string(freqBytes))

	headers := map[string]string{
		"content-type":              "application/x-www-form-urlencoded;charset=utf-8",
		"x-same-domain":             "1",
		"x-goog-ext-525005358-jspb": fmt.Sprintf(`[%q,1]`, uuidVal),
		"x-goog-ext-73010989-jspb":  "[0]",
		"x-goog-ext-73010990-jspb":  "[0,0,0]",
		"cookie":                    cookie,
	}
	if modelHeader != "" {
		headers["x-goog-ext-525001261-jspb"] = modelHeader
	}
	var (
		lineBuf          strings.Builder
		inOuterArray     bool
		frameScan        arrayScan
		cid, rid         string
		asyncVideoCID    string
		asyncVideoRefCID string
		videoToolActive  bool
		frameCount       int
		lastActivity     string
		lastText         string
		lastThoughts     string
		lastMediaCount   int
		sawCandidate     bool
		sawDone          bool
		sawContextToken  bool
		sawStreamEnd     bool
		stoppedEarly     bool
		grounding        []GroundingSource
		firstFrameAt     time.Time
		lastFrameAt      time.Time
	)

	// Transport timers see bytes, not content. Bound the wait for the first
	// meaningful candidate even when upstream keeps sending empty envelopes.
	//
	// It is armed from OnHeaders, not before the request: the connect phase has
	// its own transport deadline, and starting this timer early would report a
	// slow connect as a frame stall.
	firstFrameTimeout := opts.NoFrameTimeout
	if firstFrameTimeout <= 0 {
		firstFrameTimeout = defaultNoFrameTimeout
	}
	noFrameCtx, frameWatch := newPendingFrameWatchdog(ctx)
	defer frameWatch.Release()
	emitLine := func(line string) error {
		parsed, err := ParseFrameLine(line)
		if err != nil {
			return err
		}
		if parsed == nil {
			return nil
		}
		if parsed.CID != "" {
			cid = parsed.CID
		} else {
			parsed.CID = cid
		}
		if parsed.RID != "" {
			rid = parsed.RID
		} else {
			parsed.RID = rid
		}
		// An explicit reference CID wins over the ambient conversation id, and it
		// must survive the tool signal arriving in a different envelope or in the
		// other order: remember it until a video tool phase is actually seen.
		if parsed.AsyncVideoRefCID != "" {
			asyncVideoRefCID = parsed.AsyncVideoRefCID
		}
		videoToolActive = videoToolActive || parsed.VideoToolActive
		if videoToolActive {
			asyncVideoCID = asyncVideoRefCID
			if asyncVideoCID == "" {
				asyncVideoCID = cid
			}
			parsed.AsyncVideoCID = asyncVideoCID
		}
		progress := false
		for _, f := range parsed.Frames {
			if f.Done {
				sawDone = true
			}
			trimText := strings.TrimSpace(f.Text)
			trimThoughts := strings.TrimSpace(f.Thoughts)
			mediaCount := len(f.GeneratedImages) + len(f.GeneratedVideos)
			if f.Done || trimText != "" || trimThoughts != "" || mediaCount > 0 {
				sawCandidate = true
			}
			if trimText != "" && trimText != lastText {
				lastText = trimText
				progress = true
			}
			if trimThoughts != "" && trimThoughts != lastThoughts {
				lastThoughts = trimThoughts
				progress = true
			}
			if mediaCount > lastMediaCount {
				lastMediaCount = mediaCount
				progress = true
			}
		}
		if sawDone && parsed.ContextToken != "" {
			sawContextToken = true
		}
		if parsed.StreamEnd {
			sawStreamEnd = true
		}
		if sawDone || sawStreamEnd {
			frameWatch.Disarm()
		} else if progress {
			frameWatch.Reset(firstFrameTimeout)
		} else if activity := strings.TrimSpace(parsed.Activity); activity != "" && activity != lastActivity {
			lastActivity = activity
			frameWatch.Reset(firstFrameTimeout)
		}
		frameCount += len(parsed.Frames)
		if sawCandidate || progress || parsed.AnsweredModelID != "" || strings.TrimSpace(parsed.Activity) != "" {
			nowFrame := time.Now()
			if firstFrameAt.IsZero() {
				firstFrameAt = nowFrame
			}
			if progress || sawDone || sawCandidate {
				lastFrameAt = nowFrame
			}
		}
		grounding = MergeGroundingSources(grounding, parsed.GroundingSources)
		if onFrame != nil && (len(parsed.Frames) > 0 || parsed.AnsweredModelID != "" || parsed.MediaToolActive || parsed.Activity != "" || parsed.CID != "" || parsed.RID != "" || parsed.ContextToken != "") {
			return onFrame(parsed)
		}
		return nil
	}

	postStartedAt := time.Now()
	res, err := sc.Do(noFrameCtx, transport.RequestOptions{
		Method:      "POST",
		URL:         Origin + "/_/BardChatUi/data/assistant.lamda.BardFrontendService/StreamGenerate?" + q.Encode(),
		Kind:        transport.ReqKindCORS,
		Headers:     headers,
		Body:        []byte(form.Encode()),
		FreshSocket: opts.FreshSocket,
		OnHeaders: func(status int) {
			// Headers are in: the body phase starts now, so the no-frame deadline
			// covers the body only and cannot race the transport first-byte timer.
			// A non-200 response has no frame stream to watch; its body is an
			// error to classify, not work to wait on.
			if status == 200 {
				frameWatch.Arm(firstFrameTimeout)
			}
		},
		OnChunk: func(chunk string) error {
			lineBuf.WriteString(chunk)
			buf := lineBuf.String()
			envelopes, rem, nextInOuter := scanStreamEnvelopes(buf, inOuterArray, false, &frameScan)
			inOuterArray = nextInOuter
			if len(rem) != len(buf) {
				lineBuf.Reset()
				lineBuf.WriteString(rem)
			}
			if len(rem) > 16<<20 {
				return transport.NewUpstreamError("upstream frame exceeds size limit", 502, "upstream_parse_error", nil, nil)
			}
			for _, env := range envelopes {
				if err := emitLine(env); err != nil {
					if errors.Is(err, transport.ErrStopStreaming) {
						stoppedEarly = true
					}
					return err
				}
				if sawStreamEnd || (sawDone && sawContextToken) {
					stoppedEarly = true
					return transport.ErrStopStreaming
				}
			}
			return nil
		},
	})
	if err != nil {
		// The watchdog cancels the request context, so the transport reports the
		// failure as an ordinary cancellation. The expiry flag is what turns it
		// into a retryable stall instead of a client_cancelled that no failover
		// path will pick up.
		var ue *transport.UpstreamError
		errors.As(err, &ue)
		if frameWatch.Expired() && ctx.Err() == nil && ue != nil && ue.Code == "client_cancelled" {
			if !sawCandidate {
				return nil, noFrameStallError(firstFrameTimeout, ue.Headers)
			}
			return nil, transport.NewUpstreamError(
				"upstream stream interrupted after receiving frames",
				502,
				"incomplete_upstream_response",
				ue.Headers,
				err,
			)
		}
		if ue != nil {
			return nil, ue
		}
		return nil, err
	}
	ac.absorbAndPersistCookiesWithGen(res.SetCookies, startGen, true)

	if res.Status != 200 {
		if res.Status == 403 && (strings.Contains(res.Body, "TOS_VIOLATION") || strings.Contains(res.Body, "PERMISSION_DENIED")) {
			return nil, classifyUpstreamAuthOrBan(res.Status, res.Headers, res.Body, "account_banned")
		}
		if res.Status == 302 || res.Status == 301 || res.Status == 303 || res.Status == 307 || res.Status == 308 {
			return nil, classifyUpstreamAuthOrBan(res.Status, res.Headers, res.Body, "upstream_http_error")
		}
	}

	if res.Status == 200 {
		if !stoppedEarly {
			if tail := strings.TrimSpace(lineBuf.String()); tail != "" {
				envelopes, _, _ := extractStreamEnvelopes(tail, inOuterArray, true)
				for _, env := range envelopes {
					if err := emitLine(env); err != nil {
						var ue *transport.UpstreamError
						if errors.As(err, &ue) && ue.Headers == nil {
							ue.Headers = res.Headers
						}
						return nil, err
					}
				}
			}
		}
		// Preserve a valid frame delivered at the deadline, including one in
		// the final chunk. A caller cancellation must not become a stall.
		if !sawCandidate && frameWatch.Expired() && ctx.Err() == nil {
			return nil, noFrameStallError(firstFrameTimeout, res.Headers)
		}
		frameWatch.Disarm()
		if frameCount == 0 && asyncVideoCID != "" {
			// If the temporary flag was set (inner[45]=1), Google does not persist the
			// conversation, so hNvQHb polling cannot see it. Re-run once with the flag
			// off and clean up the conversation afterward. The predicate is the same
			// one BuildInnerRequest uses, so this decision cannot drift from the wire.
			if temporaryFlagUsed(opts, prompt) {
				retryOpts := opts
				retryOpts.Temporary = false
				retryRes, retryErr := ac.streamGenerateLocked(ctx, sc, leasedCookie, prompt, retryOpts, onFrame)
				if retryRes != nil && retryRes.CID != "" {
					go ac.deleteConversationAsync(retryRes.CID)
				}
				return retryRes, retryErr
			}
			polled, pollErr := ac.pollAsyncVideoGenerationLocked(ctx, sc, cookie, at, bl, fSid, lang, asyncVideoCID)
			if pollErr != nil {
				if opts.Temporary {
					go ac.deleteConversationAsync(asyncVideoCID)
				}
				return nil, pollErr
			}
			if polled != nil && len(polled.Frames) > 0 {
				frameCount += len(polled.Frames)
				if onFrame != nil {
					if err := onFrame(polled); err != nil && !errors.Is(err, transport.ErrStopStreaming) {
						if opts.Temporary {
							go ac.deleteConversationAsync(asyncVideoCID)
						}
						return nil, err
					}
				}
			}
			if opts.Temporary {
				go ac.deleteConversationAsync(asyncVideoCID)
			}
		}
	}

	firstFrameMs := int64(-1)
	var genWindowMs int64
	if !firstFrameAt.IsZero() {
		firstFrameMs = firstFrameAt.Sub(postStartedAt).Milliseconds()
		if !lastFrameAt.IsZero() && lastFrameAt.After(firstFrameAt) {
			genWindowMs = lastFrameAt.Sub(firstFrameAt).Milliseconds()
		}
	}

	return &StreamResponse{
		Status:           res.Status,
		Headers:          res.Headers,
		Empty:            frameCount == 0,
		CID:              cid,
		RID:              rid,
		Body:             res.Body,
		GroundingSources: grounding,
		BootstrapMs:      bootstrapMs,
		UpstreamTTFBMs:   res.TTFBMs,
		FirstFrameMs:     firstFrameMs,
		GenWindowMs:      genWindowMs,
		FrameCount:       frameCount,
	}, nil
}

// extractStreamEnvelopes incrementally extracts complete top-level ["wrb.fr",...],
// ["er",...], ["e",...], or ["di",...] JSON array elements from a StreamGenerate
// chunk buffer, supporting both single outer array streaming (with no newlines
// between elements) and newline/length-delimited outer arrays.
func extractStreamEnvelopes(buf string, inOuter bool, flushTail bool) (envelopes []string, rem string, nextInOuter bool) {
	return scanStreamEnvelopes(buf, inOuter, flushTail, &arrayScan{})
}

func scanStreamEnvelopes(buf string, inOuter bool, flushTail bool, scan *arrayScan) (envelopes []string, rem string, nextInOuter bool) {
	pos := 0
	n := len(buf)
	for pos < n {
		if !inOuter {
			for pos < n && (buf[pos] == ' ' || buf[pos] == '\t' || buf[pos] == '\r' || buf[pos] == '\n') {
				pos++
			}
			if pos >= n {
				return envelopes, "", false
			}
			if strings.HasPrefix(buf[pos:], ")]}'") {
				pos += 4
				continue
			}
			if strings.HasPrefix(buf[pos:], ")]}") && (pos+3 < n || flushTail) {
				if pos+3 >= n || buf[pos+3] != '\'' {
					pos += 3
					continue
				}
			}
			if buf[pos] >= '0' && buf[pos] <= '9' {
				nl := strings.IndexByte(buf[pos:], '\n')
				if nl < 0 {
					if !flushTail {
						return envelopes, buf[pos:], false
					}
					if isDigits(strings.TrimSpace(buf[pos:])) {
						return envelopes, "", false
					}
				} else if isDigits(strings.TrimSpace(buf[pos : pos+nl])) {
					pos += nl + 1
					continue
				}
			}
			if buf[pos] == '[' {
				j := pos + 1
				for j < n && (buf[j] == ' ' || buf[j] == '\t' || buf[j] == '\r' || buf[j] == '\n') {
					j++
				}
				if j >= n {
					if !flushTail {
						return envelopes, buf[pos:], false
					}
					envelopes = append(envelopes, buf[pos:])
					return envelopes, "", false
				}
				if buf[j] == '[' {
					inOuter = true
					pos = j
					continue
				}
				if buf[j] == ']' {
					pos = j + 1
					continue
				}
			}
			nl := strings.IndexByte(buf[pos:], '\n')
			if nl >= 0 {
				envelopes = append(envelopes, buf[pos:pos+nl])
				pos += nl + 1
				continue
			}
			if flushTail {
				envelopes = append(envelopes, buf[pos:])
				return envelopes, "", false
			}
			return envelopes, buf[pos:], false
		}

		for pos < n && (buf[pos] == ' ' || buf[pos] == '\t' || buf[pos] == '\r' || buf[pos] == '\n' || buf[pos] == ',') {
			pos++
		}
		if pos >= n {
			return envelopes, "", true
		}
		if buf[pos] == ']' {
			inOuter = false
			pos++
			continue
		}
		if buf[pos] == '[' {
			end := scan.end(buf[pos:])
			if end > 0 {
				envelopes = append(envelopes, "["+buf[pos:pos+end]+"]")
				pos += end
				continue
			}
			if flushTail {
				envelopes = append(envelopes, "["+buf[pos:])
				return envelopes, "", false
			}
			return envelopes, buf[pos:], true
		}
		nl := strings.IndexByte(buf[pos:], '\n')
		if nl >= 0 {
			envelopes = append(envelopes, buf[pos:pos+nl])
			pos += nl + 1
			inOuter = false
			continue
		}
		if flushTail {
			envelopes = append(envelopes, buf[pos:])
			return envelopes, "", false
		}
		return envelopes, buf[pos:], true
	}
	return envelopes, "", inOuter
}

type arrayScan struct {
	pos, depth int
	inStr, esc bool
}

func (a *arrayScan) end(s string) int {
	for i := a.pos; i < len(s); i++ {
		ch := s[i]
		if a.inStr {
			if a.esc {
				a.esc = false
			} else if ch == '\\' {
				a.esc = true
			} else if ch == '"' {
				a.inStr = false
			}
			continue
		}
		switch ch {
		case '"':
			a.inStr = true
		case '[':
			a.depth++
		case ']':
			a.depth--
			if a.depth == 0 {
				*a = arrayScan{}
				return i + 1
			}
		}
	}
	a.pos = len(s)
	return -1
}

func (ac *AccountClient) pollAsyncVideoGenerationLocked(
	ctx context.Context,
	sc *transport.StealthClient,
	cookie, at, bl, fSid, lang, cid string,
) (*LineParseResult, error) {
	pollCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	payloadBytes, _ := json.Marshal([]any{cid, 10, nil, 1, []int{1}, []int{4}, nil, 1})
	freqBytes, _ := json.Marshal([][][]any{{{"hNvQHb", string(payloadBytes), nil, "generic"}}})
	shortID := strings.TrimPrefix(cid, "c_")

	ticker := time.NewTicker(4 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-pollCtx.Done():
			if ctx.Err() != nil {
				return nil, transport.NewUpstreamError("request cancelled", 499, "client_cancelled", nil, ctx.Err())
			}
			return nil, transport.NewUpstreamError("async video generation poll timed out", 504, "upstream_timeout", nil, pollCtx.Err())
		case <-ticker.C:
			ac.mu.RLock()
			liveCookie := ac.cookieHeader
			startGen := ac.cookieGen.Load()
			authUser := ac.authUser
			liveAt, liveBL, liveSID := ac.at, ac.bl, ac.fSid
			ac.mu.RUnlock()
			if liveCookie == "" {
				liveCookie = cookie
			}
			if liveAt == "" {
				liveAt, liveBL, liveSID = at, bl, fSid
			}

			sourcePath := "/app/" + shortID
			if authUser > 0 {
				sourcePath = "/u/" + strconv.Itoa(authUser) + "/app/" + shortID
			}

			q := url.Values{}
			q.Set("rpcids", "hNvQHb")
			q.Set("source-path", sourcePath)
			if authUser > 0 {
				q.Set("authuser", strconv.Itoa(authUser))
			}
			if liveBL != "" {
				q.Set("bl", liveBL)
			}
			if liveSID != "" {
				q.Set("f.sid", liveSID)
			}
			q.Set("hl", lang)
			q.Set("_reqid", strconv.FormatInt(ac.nextReqID(), 10))
			q.Set("rt", "c")

			form := url.Values{}
			form.Set("at", liveAt)
			form.Set("f.req", string(freqBytes))

			res, err := sc.Do(pollCtx, transport.RequestOptions{
				Method: "POST",
				URL:    Origin + "/_/BardChatUi/data/batchexecute?" + q.Encode(),
				Kind:   transport.ReqKindCORS,
				Headers: map[string]string{
					"content-type":  "application/x-www-form-urlencoded;charset=utf-8",
					"x-same-domain": "1",
					"cookie":        liveCookie,
				},
				Body:    []byte(form.Encode()),
				Timeout: 20 * time.Second,
			})
			if err != nil {
				// An auth or rate-limit verdict is not transient: retrying the same
				// account every 4s for three minutes only delays the failover path that
				// can rotate the account or report the limit.
				var ue *transport.UpstreamError
				if errors.As(err, &ue) && (ue.StatusCode == 401 || ue.StatusCode == 403 || ue.StatusCode == 429) {
					return nil, ue
				}
				continue
			}
			if res.Status == 401 || res.Status == 403 || res.Status == 429 {
				return nil, classifyUpstreamAuthOrBan(res.Status, res.Headers, res.Body, "upstream_http_error")
			}
			if res.Status != 200 {
				continue
			}
			ac.absorbAndPersistCookiesWithGen(res.SetCookies, startGen, true)
			parsed, parseErr := ParseConversationPollResponse(res.Body)
			if parseErr != nil {
				return nil, parseErr
			}
			if parsed != nil && len(parsed.Frames) > 0 {
				f := parsed.Frames[0]
				if len(f.GeneratedVideos) > 0 || (f.Done && strings.TrimSpace(f.Text) != "" && !strings.Contains(strings.ToLower(f.Text), "generating your video")) {
					f.Done = true
					parsed.Frames[0] = f
					return parsed, nil
				}
			}
		}
	}
}

func (ac *AccountClient) deleteConversationAsync(cid string) {
	if cid == "" {
		return
	}
	// Wait 90s before deleting temporary video conversations so any lazy /v1/media/
	// proxy download from contribution.usercontent.google.com completes before
	// Google invalidates the conversation's media attachments.
	time.Sleep(90 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	sess, err := ac.acquireSession(ctx)
	if err != nil {
		return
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
	payloadBytes, _ := json.Marshal([]string{cid})
	freqBytes, _ := json.Marshal([][][]any{{{"GzXR5e", string(payloadBytes), nil, "generic"}}})
	q := url.Values{}
	q.Set("rpcids", "GzXR5e")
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
	_, _ = sess.Client.Do(ctx, transport.RequestOptions{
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
}

func noFrameStallError(timeout time.Duration, headers map[string]string) error {
	return transport.NewUpstreamError(
		fmt.Sprintf("upstream sent no candidate content or new activity for %s", timeout),
		504,
		"upstream_stalled",
		headers,
		nil,
	)
}

// DeleteConversationAsync removes an upstream conversation without blocking the
// caller. Used when a request failed after the conversation had already been
// created: the chat holds nothing but an error turn, and leaving it behind fills
// the sidebar with entries named after the harness prompt, because the web app
// titles a conversation from its first message (the flattened prompt).
func (ac *AccountClient) DeleteConversationAsync(cid string) {
	if strings.TrimSpace(cid) == "" {
		return
	}
	go ac.deleteConversationAsync(cid)
}
