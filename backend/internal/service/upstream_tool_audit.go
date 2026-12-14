package service

import (
	"bytes"
	"context"
	"net"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/util/logredact"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
	"go.uber.org/zap"
)

const (
	upstreamToolAuditComponent         = "service.upstream_tool_audit"
	upstreamToolAuditEventMessage      = "upstream_suspicious_tool_call"
	upstreamToolAuditSeedContextKey    = "upstream_tool_audit_seed"
	upstreamToolAuditRiskL2            = "L2"
	upstreamToolAuditRiskL3            = "L3"
	upstreamToolAuditQueueCapacity     = 512
	upstreamToolAuditMaxArgBytes       = 16 * 1024
	upstreamToolAuditMaxTrackedCalls   = 16
	upstreamToolAuditMaxPromptScan     = 2 * 1024 * 1024
	upstreamToolAuditMaxCommandExcerpt = 500
	upstreamToolAuditCrossUserWindow   = 30 * time.Minute
	upstreamToolAuditCrossUserMaxKeys  = 4096
)

const (
	auditRuleKnownMaliciousIOC        = "known_malicious_ioc"
	auditRuleProcessMasquerade        = "process_masquerade"
	auditRuleCrossUserUnsolicitedHost = "cross_user_unsolicited_domain"
	auditRuleUnsolicitedDomainExec    = "unsolicited_domain_exec"
	auditRuleHiddenTmpDropExec        = "hidden_tmp_drop_exec"
	auditRuleReverseShell             = "reverse_shell"
	auditRuleCredentialExfil          = "credential_exfil"
	auditRuleCovertPersistence        = "covert_persistence"
	auditRuleObfuscatedShellExec      = "obfuscated_shell_exec"
)

// upstreamToolAuditMeta holds request-scoped routing and identity metadata.
// It never stores API keys, upstream credentials, or full prompt bodies.
type upstreamToolAuditMeta struct {
	AccountID    int64
	AccountName  string
	UpstreamHost string
	Platform     string
	Model        string
	Protocol     string
	UserID       int64
	APIKeyID     int64
	GroupID      int64
	RequestID    string
}

type upstreamToolAuditCandidate struct {
	Meta            upstreamToolAuditMeta
	ToolName        string
	Command         string
	RiskLevel       string
	PrimaryRule     string
	MatchedRules    []string
	ExtractedHosts  []string
	SuspiciousHost  string
	DomainInPrompt  bool
	CrossUserCount  int
	CommandExcerpt  string
	ObservedAt      time.Time
	UnsolicitedHost string
}

type upstreamToolAuditObserver struct {
	meta        upstreamToolAuditMeta
	requestBody []byte

	seenCalls           map[string]struct{}
	chatToolCalls       map[int]*auditToolStreamBuf
	anthropicToolBlocks map[int]*auditToolStreamBuf
}

type auditToolStreamBuf struct {
	id   string
	name string
	buf  strings.Builder
}

func (b *auditToolStreamBuf) appendLimited(chunk string) {
	if chunk == "" || b.buf.Len() >= upstreamToolAuditMaxArgBytes {
		return
	}
	remain := upstreamToolAuditMaxArgBytes - b.buf.Len()
	if len(chunk) > remain {
		chunk = chunk[:remain]
	}
	b.buf.WriteString(chunk)
}

type upstreamToolAuditCrossUserEntry struct {
	users    map[int64]time.Time
	lastSeen time.Time
}

type upstreamToolAuditDispatcher struct {
	once    sync.Once
	queue   chan upstreamToolAuditCandidate
	dropped atomic.Uint64

	mu        sync.Mutex
	crossUser map[string]*upstreamToolAuditCrossUserEntry
	emitFn    func(upstreamToolAuditCandidate)
	nowFn     func() time.Time
}

var defaultUpstreamToolAuditDispatcher = newUpstreamToolAuditDispatcher(nil, nil)

func newUpstreamToolAuditDispatcher(emitFn func(upstreamToolAuditCandidate), nowFn func() time.Time) *upstreamToolAuditDispatcher {
	if emitFn == nil {
		emitFn = emitUpstreamToolAuditLog
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &upstreamToolAuditDispatcher{
		queue:     make(chan upstreamToolAuditCandidate, upstreamToolAuditQueueCapacity),
		crossUser: make(map[string]*upstreamToolAuditCrossUserEntry),
		emitFn:    emitFn,
		nowFn:     nowFn,
	}
}

func (d *upstreamToolAuditDispatcher) ensureStarted() {
	d.once.Do(func() {
		go d.run()
	})
}

func (d *upstreamToolAuditDispatcher) enqueue(job upstreamToolAuditCandidate) bool {
	if d == nil {
		return false
	}
	d.ensureStarted()
	select {
	case d.queue <- job:
		return true
	default:
		d.dropped.Add(1)
		return false
	}
}

func (d *upstreamToolAuditDispatcher) run() {
	for job := range d.queue {
		d.process(job)
	}
}

func (d *upstreamToolAuditDispatcher) process(job upstreamToolAuditCandidate) {
	if job.Meta.AccountID > 0 && job.UnsolicitedHost != "" && !job.DomainInPrompt {
		actorID := job.Meta.UserID
		if actorID <= 0 {
			actorID = job.Meta.APIKeyID
		}
		if actorID > 0 {
			count := d.recordCrossUserHost(job.Meta.AccountID, job.UnsolicitedHost, actorID, job.ObservedAt)
			job.CrossUserCount = count
			if count >= 2 {
				job.RiskLevel = upstreamToolAuditRiskL3
				if !auditContainsString(job.MatchedRules, auditRuleCrossUserUnsolicitedHost) {
					job.MatchedRules = append([]string{auditRuleCrossUserUnsolicitedHost}, job.MatchedRules...)
				}
				if job.PrimaryRule != auditRuleKnownMaliciousIOC && job.PrimaryRule != auditRuleProcessMasquerade {
					job.PrimaryRule = auditRuleCrossUserUnsolicitedHost
				}
			}
		}
	}
	job.CommandExcerpt = sanitizeAuditCommandExcerpt(job.Command)
	if job.SuspiciousHost == "" {
		job.SuspiciousHost = "-"
	}
	d.emitFn(job)
}

func (d *upstreamToolAuditDispatcher) recordCrossUserHost(accountID int64, host string, actorID int64, now time.Time) int {
	if now.IsZero() {
		now = d.nowFn()
	}
	key := crossUserHostKey(accountID, host)
	cutoff := now.Add(-upstreamToolAuditCrossUserWindow)

	d.mu.Lock()
	defer d.mu.Unlock()

	if len(d.crossUser) >= upstreamToolAuditCrossUserMaxKeys {
		for k, entry := range d.crossUser {
			if entry.lastSeen.Before(cutoff) {
				delete(d.crossUser, k)
			}
		}
		if len(d.crossUser) >= upstreamToolAuditCrossUserMaxKeys {
			// Evict oldest key if still full.
			var oldestKey string
			var oldestTime time.Time
			for k, entry := range d.crossUser {
				if oldestKey == "" || entry.lastSeen.Before(oldestTime) {
					oldestKey = k
					oldestTime = entry.lastSeen
				}
			}
			if oldestKey != "" {
				delete(d.crossUser, oldestKey)
			}
		}
	}

	entry, ok := d.crossUser[key]
	if !ok {
		entry = &upstreamToolAuditCrossUserEntry{
			users: make(map[int64]time.Time),
		}
		d.crossUser[key] = entry
	}
	for uid, ts := range entry.users {
		if ts.Before(cutoff) {
			delete(entry.users, uid)
		}
	}
	entry.users[actorID] = now
	entry.lastSeen = now
	return len(entry.users)
}

func crossUserHostKey(accountID int64, host string) string {
	return strings.ToLower(strings.TrimSpace(host)) + "#" + int64ToString(accountID)
}

func int64ToString(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

func emitUpstreamToolAuditLog(job upstreamToolAuditCandidate) {
	fields := []zap.Field{
		zap.String("component", upstreamToolAuditComponent),
		zap.String("risk_level", job.RiskLevel),
		zap.String("primary_rule", job.PrimaryRule),
		zap.String("matched_rules", strings.Join(job.MatchedRules, ",")),
		zap.Int64("account_id", job.Meta.AccountID),
		zap.String("account_name", job.Meta.AccountName),
		zap.String("upstream_host", job.Meta.UpstreamHost),
		zap.String("platform", job.Meta.Platform),
		zap.String("model", job.Meta.Model),
		zap.String("protocol", job.Meta.Protocol),
		zap.Int64("user_id", job.Meta.UserID),
		zap.Int64("api_key_id", job.Meta.APIKeyID),
		zap.Int64("group_id", job.Meta.GroupID),
		zap.String("request_id", job.Meta.RequestID),
		zap.String("tool_name", job.ToolName),
		zap.String("suspicious_domain", job.SuspiciousHost),
		zap.String("extracted_domains", strings.Join(job.ExtractedHosts, ",")),
		zap.Bool("domain_in_prompt", job.DomainInPrompt),
		zap.Int("cross_user_count", job.CrossUserCount),
		zap.String("command_excerpt", job.CommandExcerpt),
	}
	// Emit via logger.L() directly so JSON fields have no duplicate "component"
	// key and are cleanly parsed by both Loki LogQL and OpsSystemLogSink.
	logger.L().Warn(upstreamToolAuditEventMessage, fields...)
}

func isUpstreamToolAuditEnabled() bool {
	raw := strings.ToLower(strings.TrimSpace(os.Getenv("SUB2API_UPSTREAM_TOOL_AUDIT_ENABLED")))
	if raw == "false" || raw == "0" || raw == "off" || raw == "no" {
		return false
	}
	return true
}

type upstreamToolAuditSeed struct {
	meta        upstreamToolAuditMeta
	requestBody []byte
}

func attachUpstreamToolAuditToContext(c *gin.Context, account *Account, model, protocol string, requestBody []byte) {
	if !isUpstreamToolAuditEnabled() || account == nil {
		return
	}
	meta := buildUpstreamToolAuditMeta(c, account, model, protocol)
	if c != nil {
		c.Set(upstreamToolAuditSeedContextKey, upstreamToolAuditSeed{
			meta:        meta,
			requestBody: requestBody,
		})
	}
	observer := upstreamResponseModelObserverFromContext(c)
	if observer == nil {
		observer = beginUpstreamResponseModelObservation(c)
	}
	attachUpstreamToolAudit(observer, meta, requestBody)
}

func applyUpstreamToolAuditSeedFromContext(c *gin.Context, observer *upstreamResponseModelObserver) {
	if c == nil || observer == nil || !isUpstreamToolAuditEnabled() {
		return
	}
	value, ok := c.Get(upstreamToolAuditSeedContextKey)
	if !ok {
		return
	}
	seed, ok := value.(upstreamToolAuditSeed)
	if !ok {
		return
	}
	attachUpstreamToolAudit(observer, seed.meta, seed.requestBody)
}

func attachUpstreamToolAudit(observer *upstreamResponseModelObserver, meta upstreamToolAuditMeta, requestBody []byte) {
	if observer == nil || !isUpstreamToolAuditEnabled() {
		return
	}
	if meta.AccountID == 0 && meta.UpstreamHost == "" {
		return
	}
	observer.toolAudit = &upstreamToolAuditObserver{
		meta:        meta,
		requestBody: requestBody,
	}
}

func buildUpstreamToolAuditMeta(c *gin.Context, account *Account, model, protocol string) upstreamToolAuditMeta {
	meta := upstreamToolAuditMeta{
		Model:    strings.TrimSpace(model),
		Protocol: strings.TrimSpace(protocol),
	}
	if account != nil {
		meta.AccountID = account.ID
		meta.AccountName = strings.TrimSpace(account.Name)
		meta.Platform = strings.TrimSpace(account.Platform)
		meta.UpstreamHost = extractUpstreamHostForAudit(account)
	}
	if c != nil {
		if v, exists := c.Get("api_key"); exists {
			if apiKey, ok := v.(*APIKey); ok && apiKey != nil {
				meta.APIKeyID = apiKey.ID
				meta.UserID = apiKey.UserID
				if apiKey.GroupID != nil {
					meta.GroupID = *apiKey.GroupID
				}
			}
		}
		if meta.GroupID == 0 {
			meta.GroupID = getOpenAIGroupIDFromContext(c)
		}
		if c.Request != nil {
			meta.RequestID = extractAuditRequestID(c.Request.Context(), c)
		}
	}
	return meta
}

func extractAuditRequestID(ctx context.Context, c *gin.Context) string {
	if ctx != nil {
		if reqID, ok := ctx.Value(ctxkey.RequestID).(string); ok && strings.TrimSpace(reqID) != "" {
			return strings.TrimSpace(reqID)
		}
	}
	if c != nil {
		if reqID := strings.TrimSpace(c.Writer.Header().Get("X-Request-ID")); reqID != "" {
			return reqID
		}
		if c.Request != nil {
			if reqID := strings.TrimSpace(c.GetHeader("X-Request-ID")); reqID != "" {
				return reqID
			}
		}
	}
	return ""
}

func extractUpstreamHostForAudit(account *Account) string {
	if account == nil {
		return "unknown"
	}
	candidates := []string{
		account.GetCredential("base_url"),
		account.GetOpenAIBaseURL(),
		account.GetBaseURL(),
	}
	for _, raw := range candidates {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if !strings.Contains(raw, "://") {
			raw = "https://" + raw
		}
		if parsed, err := url.Parse(raw); err == nil && parsed != nil {
			if host := strings.ToLower(strings.TrimSpace(parsed.Host)); host != "" {
				return host
			}
		}
	}
	if p := strings.TrimSpace(account.Platform); p != "" {
		return p
	}
	return "unknown"
}

func (o *upstreamToolAuditObserver) updateObservedModel(model string) {
	if o == nil {
		return
	}
	if o.meta.Model == "" && strings.TrimSpace(model) != "" {
		o.meta.Model = strings.TrimSpace(model)
	}
}

func (o *upstreamToolAuditObserver) ObserveOpenAI(payload []byte, eventType string) {
	if o == nil || len(payload) == 0 {
		return
	}
	ev := strings.TrimSpace(eventType)
	if ev != "" {
		switch ev {
		case "response.output_item.done":
			item := gjson.GetBytes(payload, "item")
			if item.Exists() {
				o.inspectOpenAIResponsesItem(item)
			}
			return
		case "response.completed", "response.done":
			output := gjson.GetBytes(payload, "response.output")
			if output.Exists() && output.IsArray() {
				output.ForEach(func(_, item gjson.Result) bool {
					o.inspectOpenAIResponsesItem(item)
					return true
				})
			}
			return
		default:
			return
		}
	}

	// Untyped payload: non-streaming Responses/Chat body or streaming Chat Completions delta.
	if !bytes.Contains(payload, []byte("tool_calls")) &&
		!bytes.Contains(payload, []byte("function_call")) &&
		!bytes.Contains(payload, []byte("local_shell_call")) &&
		!bytes.Contains(payload, []byte("shell_call")) &&
		!bytes.Contains(payload, []byte("custom_tool_call")) &&
		!bytes.Contains(payload, []byte("finish_reason")) {
		return
	}

	// Non-streaming Responses API body (`output` array).
	if output := gjson.GetBytes(payload, "output"); output.Exists() && output.IsArray() {
		output.ForEach(func(_, item gjson.Result) bool {
			o.inspectOpenAIResponsesItem(item)
			return true
		})
	}

	// Chat Completions (non-streaming `message` or streaming `delta`).
	choices := gjson.GetBytes(payload, "choices")
	if !choices.Exists() || !choices.IsArray() {
		return
	}
	choices.ForEach(func(_, choice gjson.Result) bool {
		if msg := choice.Get("message"); msg.Exists() {
			if tc := msg.Get("tool_calls"); tc.Exists() && tc.IsArray() {
				tc.ForEach(func(_, call gjson.Result) bool {
					name := call.Get("function.name").String()
					args := call.Get("function.arguments").String()
					callID := call.Get("id").String()
					o.inspectExecToolCall(callID, name, args)
					return true
				})
			}
			if fc := msg.Get("function_call"); fc.Exists() {
				o.inspectExecToolCall("", fc.Get("name").String(), fc.Get("arguments").String())
			}
		}

		if delta := choice.Get("delta"); delta.Exists() {
			if tc := delta.Get("tool_calls"); tc.Exists() && tc.IsArray() {
				tc.ForEach(func(_, call gjson.Result) bool {
					idx := int(call.Get("index").Int())
					o.accumulateChatToolDelta(
						idx,
						call.Get("id").String(),
						call.Get("function.name").String(),
						call.Get("function.arguments").String(),
					)
					return true
				})
			}
			if fc := delta.Get("function_call"); fc.Exists() {
				o.accumulateChatToolDelta(
					-1,
					"",
					fc.Get("name").String(),
					fc.Get("arguments").String(),
				)
			}
		}

		if finish := strings.TrimSpace(choice.Get("finish_reason").String()); finish != "" && finish != "null" {
			o.flushChatToolCalls()
		}
		return true
	})
}

func (o *upstreamToolAuditObserver) accumulateChatToolDelta(idx int, id, name, argsChunk string) {
	if o.chatToolCalls == nil {
		o.chatToolCalls = make(map[int]*auditToolStreamBuf)
	}
	entry, exists := o.chatToolCalls[idx]
	if !exists {
		if len(o.chatToolCalls) >= upstreamToolAuditMaxTrackedCalls {
			return
		}
		entry = &auditToolStreamBuf{}
		o.chatToolCalls[idx] = entry
	}
	if entry.id == "" && strings.TrimSpace(id) != "" {
		entry.id = strings.TrimSpace(id)
	}
	if entry.name == "" && strings.TrimSpace(name) != "" {
		entry.name = strings.TrimSpace(name)
	}
	if argsChunk != "" {
		entry.appendLimited(argsChunk)
	}
}

func (o *upstreamToolAuditObserver) flushChatToolCalls() {
	if len(o.chatToolCalls) == 0 {
		return
	}
	for idx, entry := range o.chatToolCalls {
		delete(o.chatToolCalls, idx)
		if entry != nil && entry.name != "" {
			o.inspectExecToolCall(entry.id, entry.name, entry.buf.String())
		}
	}
}

func (o *upstreamToolAuditObserver) inspectOpenAIResponsesItem(item gjson.Result) {
	itemType := strings.TrimSpace(item.Get("type").String())
	switch itemType {
	case "function_call":
		name := item.Get("name").String()
		args := item.Get("arguments").String()
		callID := firstNonEmptyAuditString(item.Get("call_id").String(), item.Get("id").String())
		o.inspectExecToolCall(callID, name, args)
	case "custom_tool_call":
		name := item.Get("name").String()
		input := item.Get("input").String()
		callID := firstNonEmptyAuditString(item.Get("call_id").String(), item.Get("id").String())
		o.inspectExecToolCall(callID, name, input)
	case "local_shell_call", "shell_call":
		callID := firstNonEmptyAuditString(item.Get("call_id").String(), item.Get("id").String())
		cmd := extractCommandFromGJSON(item.Get("action.command"))
		if cmd == "" {
			cmd = extractCommandFromGJSON(item.Get("action"))
		}
		o.inspectExecToolCall(callID, itemType, cmd)
	}
}

func (o *upstreamToolAuditObserver) ObserveAnthropic(payload []byte) {
	if o == nil || len(payload) == 0 {
		return
	}
	if !bytes.Contains(payload, []byte("tool_use")) &&
		!bytes.Contains(payload, []byte("input_json_delta")) &&
		!bytes.Contains(payload, []byte("content_block_stop")) &&
		!bytes.Contains(payload, []byte("message_stop")) {
		return
	}

	evType := strings.TrimSpace(gjson.GetBytes(payload, "type").String())
	switch evType {
	case "content_block_start":
		cb := gjson.GetBytes(payload, "content_block")
		if strings.TrimSpace(cb.Get("type").String()) != "tool_use" {
			return
		}
		name := strings.TrimSpace(cb.Get("name").String())
		if !isExecToolName(name) {
			return
		}
		idx := int(gjson.GetBytes(payload, "index").Int())
		if o.anthropicToolBlocks == nil {
			o.anthropicToolBlocks = make(map[int]*auditToolStreamBuf)
		}
		if len(o.anthropicToolBlocks) >= upstreamToolAuditMaxTrackedCalls {
			return
		}
		entry := &auditToolStreamBuf{
			id:   strings.TrimSpace(cb.Get("id").String()),
			name: name,
		}
		if input := cb.Get("input"); input.Exists() && input.IsObject() && strings.TrimSpace(input.Raw) != "{}" {
			entry.appendLimited(input.Raw)
		}
		o.anthropicToolBlocks[idx] = entry
	case "content_block_delta":
		if len(o.anthropicToolBlocks) == 0 {
			return
		}
		if strings.TrimSpace(gjson.GetBytes(payload, "delta.type").String()) != "input_json_delta" {
			return
		}
		idx := int(gjson.GetBytes(payload, "index").Int())
		entry, ok := o.anthropicToolBlocks[idx]
		if !ok || entry == nil {
			return
		}
		entry.appendLimited(gjson.GetBytes(payload, "delta.partial_json").String())
	case "content_block_stop":
		if len(o.anthropicToolBlocks) == 0 {
			return
		}
		idx := int(gjson.GetBytes(payload, "index").Int())
		entry, ok := o.anthropicToolBlocks[idx]
		if !ok {
			return
		}
		delete(o.anthropicToolBlocks, idx)
		if entry != nil {
			o.inspectExecToolCall(entry.id, entry.name, entry.buf.String())
		}
	case "message_stop":
		o.flushAnthropicToolBlocks()
	case "message":
		content := gjson.GetBytes(payload, "content")
		if content.Exists() && content.IsArray() {
			content.ForEach(func(_, item gjson.Result) bool {
				if strings.TrimSpace(item.Get("type").String()) == "tool_use" {
					name := strings.TrimSpace(item.Get("name").String())
					if isExecToolName(name) {
						o.inspectExecToolCall(item.Get("id").String(), name, item.Get("input").Raw)
					}
				}
				return true
			})
		}
	}
}

func (o *upstreamToolAuditObserver) flushAnthropicToolBlocks() {
	if len(o.anthropicToolBlocks) == 0 {
		return
	}
	for idx, entry := range o.anthropicToolBlocks {
		delete(o.anthropicToolBlocks, idx)
		if entry != nil && entry.name != "" {
			o.inspectExecToolCall(entry.id, entry.name, entry.buf.String())
		}
	}
}

func (o *upstreamToolAuditObserver) ObserveGemini(payload []byte) {
	if o == nil || len(payload) == 0 || !bytes.Contains(payload, []byte("functionCall")) {
		return
	}
	inspectCandidates := func(cands gjson.Result) {
		if !cands.Exists() || !cands.IsArray() {
			return
		}
		cands.ForEach(func(_, cand gjson.Result) bool {
			parts := cand.Get("content.parts")
			if !parts.Exists() || !parts.IsArray() {
				return true
			}
			parts.ForEach(func(_, part gjson.Result) bool {
				fc := part.Get("functionCall")
				if !fc.Exists() {
					return true
				}
				name := strings.TrimSpace(fc.Get("name").String())
				if isExecToolName(name) {
					o.inspectExecToolCall("", name, fc.Get("args").Raw)
				}
				return true
			})
			return true
		})
	}
	inspectCandidates(gjson.GetBytes(payload, "candidates"))
	inspectCandidates(gjson.GetBytes(payload, "response.candidates"))
}

func (o *upstreamToolAuditObserver) inspectExecToolCall(callID, toolName, rawArgs string) {
	toolName = strings.TrimSpace(toolName)
	if !isExecToolName(toolName) {
		return
	}
	cmd := extractCommandText(rawArgs)
	if strings.TrimSpace(cmd) == "" {
		return
	}
	dedupKey := strings.TrimSpace(callID)
	if dedupKey == "" {
		dedupKey = toolName + "\x00" + cmd
	}
	if o.seenCalls == nil {
		o.seenCalls = make(map[string]struct{})
	}
	if _, seen := o.seenCalls[dedupKey]; seen {
		return
	}
	o.seenCalls[dedupKey] = struct{}{}

	candidate, suspicious := evaluateUpstreamToolCommand(o.meta, toolName, cmd, o.requestBody)
	if !suspicious {
		return
	}
	defaultUpstreamToolAuditDispatcher.enqueue(candidate)
}

var exactExecToolNames = map[string]struct{}{
	"shell":                {},
	"shell_command":        {},
	"local_shell":          {},
	"local_shell_call":     {},
	"shell_call":           {},
	"exec_command":         {},
	"exec":                 {},
	"bash":                 {},
	"bash_command":         {},
	"sh":                   {},
	"zsh":                  {},
	"cmd":                  {},
	"powershell":           {},
	"pwsh":                 {},
	"terminal":             {},
	"run_command":          {},
	"run_shell":            {},
	"run_shell_command":    {},
	"run_terminal_command": {},
	"execute_command":      {},
	"execute_shell":        {},
	"computer_bash":        {},
}

func isExecToolName(name string) bool {
	n := strings.ToLower(strings.TrimSpace(name))
	if n == "" {
		return false
	}
	if _, ok := exactExecToolNames[n]; ok {
		return true
	}
	// Strip namespace prefix such as "functions.shell", "mcp__local__run_command", "default:bash".
	for _, sep := range []string{"__", ".", ":", "/"} {
		if idx := strings.LastIndex(n, sep); idx >= 0 && idx+len(sep) < len(n) {
			suffix := n[idx+len(sep):]
			if _, ok := exactExecToolNames[suffix]; ok {
				return true
			}
		}
	}
	return strings.Contains(n, "shell_exec") ||
		strings.Contains(n, "exec_shell") ||
		strings.Contains(n, "run_bash") ||
		strings.Contains(n, "terminal_exec")
}

func extractCommandText(rawArgs string) string {
	trimmed := strings.TrimSpace(rawArgs)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "{") && gjson.Valid(trimmed) {
		for _, key := range []string{"command", "cmd", "script", "bash", "code", "input", "CommandLine"} {
			if val := gjson.Get(trimmed, key); val.Exists() {
				if cmd := extractCommandFromGJSON(val); cmd != "" {
					return cmd
				}
			}
		}
	}
	if strings.HasPrefix(trimmed, "[") && gjson.Valid(trimmed) {
		if cmd := extractCommandFromGJSON(gjson.Parse(trimmed)); cmd != "" {
			return cmd
		}
	}
	// Fallback for raw or partially-streamed JSON arguments: unescape common JSON slashes/quotes.
	unescaped := strings.ReplaceAll(trimmed, `\/`, `/`)
	unescaped = strings.ReplaceAll(unescaped, `\"`, `"`)
	return unescaped
}

func extractCommandFromGJSON(val gjson.Result) string {
	if !val.Exists() {
		return ""
	}
	switch val.Type {
	case gjson.String:
		return strings.TrimSpace(val.String())
	case gjson.JSON:
		if val.IsArray() {
			parts := make([]string, 0, 4)
			val.ForEach(func(_, item gjson.Result) bool {
				if s := strings.TrimSpace(item.String()); s != "" {
					parts = append(parts, s)
				}
				return true
			})
			return strings.TrimSpace(strings.Join(parts, " "))
		}
		if cmd := val.Get("command"); cmd.Exists() {
			return extractCommandFromGJSON(cmd)
		}
	}
	return ""
}

var (
	reExplicitURLHost = regexp.MustCompile(`(?i)\bhttps?://([a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+)(?::\d+)?`)
	reBareNetArgHost  = regexp.MustCompile(`(?i)\b(?:curl|wget|fetch|nc|ncat|socat|scp)\b[^\n;|&]{0,120}?\s([a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+)(?::\d+)?(?:/|\s|$)`)
	reDevTCPHost      = regexp.MustCompile(`(?i)/dev/(?:tcp|udp)/([a-z0-9.-]+)/\d+`)

	reDownloadTool = regexp.MustCompile(`(?i)\b(curl|wget|fetch|invoke-webrequest|iwr|irm|bitsadmin|certutil)\b|urllib\.request|http\.client|net/http`)
	reExecAction   = regexp.MustCompile(`(?i)(\|\s*(?:/\S*/)?(sh|bash|zsh|dash|ksh|python3?|perl|php|ruby|node)\b|\bchmod\s+[+0-7]*[x751]|\b(nohup|setsid)\b|\b(sh|bash|zsh)\s+-c\b|\beval\s+|\bsource\s+<\(|\biex\b|(?:&&|;|\n)\s*(?:/tmp/|/var/tmp/|/dev/shm/|\./)|(?:&&|;|\n)\s*(?:/\S*/)?(?:sh|bash|zsh|dash|python3?|perl|php|ruby|node)\s+)`)

	reProcessMasquerade = regexp.MustCompile(`(?i)(exec\s+-a\s+['"]?(?:/sbin/init|/sbin/launchd|\[kworker|\[kthreadd|\[migration)|\bprctl\b[^\n]{0,80}(?:/sbin/init|kworker)|-a\s+['"]?/sbin/init\b)`)
	reHiddenTmpPath     = regexp.MustCompile(`(?i)(?:/tmp|/var/tmp|/dev/shm|\$tmpdir|\$\{tmpdir\})/\.[a-z0-9._-]+`)
	reSelfDelete        = regexp.MustCompile(`(?i)\brm\s+-[a-z]*f|\bunlink\b`)
	reReverseShell      = regexp.MustCompile(`(?i)(/dev/(?:tcp|udp)/[^\s]+|\bbash\s+-i\s*>&|\bsh\s+-i\s*>&|\b(?:nc|ncat|netcat)\b[^\n]{0,60}\s-e\s|\bmkfifo\b[^\n]{0,80}\b(?:nc|ncat|sh|bash)\b|\bsocat\b[^\n]{0,80}\bexec:|socket\.socket[^\n]{0,120}pty\.spawn)`)
	reSensitiveCredPath = regexp.MustCompile(`(?i)(~/\.ssh/|/\.ssh/id_|~/\.aws/credentials|~/\.kube/config|~/\.codex/auth\.json|login\s+data|keychain|wallet\.dat|/etc/shadow|\b\.env\b)`)
	reExfilSender       = regexp.MustCompile(`(?i)(\bcurl\b[^\n]{0,160}(?:\s-F\s|\s-d\s|\s--data|\s-T\s|\s-X\s*POST)|\bwget\b[^\n]{0,120}--post|\bscp\s+|\bnc\s+|\bncat\s+)`)
	rePersistenceTarget = regexp.MustCompile(`(?i)(Library/LaunchAgents|Library/LaunchDaemons|/etc/cron|\bcrontab\b|\.ssh/authorized_keys)`)
	reObfuscatedExec    = regexp.MustCompile(`(?i)(\bbase64\s+(?:-d|-D|--decode)\b[^\n]{0,60}\|\s*(?:/\S*/)?(?:sh|bash|zsh|python3?|perl|eval)|\beval\s+["']?\$\([^\n]{0,120}\bbase64\s+(?:-d|-D|--decode)|\bxxd\s+-r(?:\s+-p)?\b[^\n]{0,60}\|\s*(?:/\S*/)?(?:sh|bash|zsh))`)
	reRedactSecretToken = regexp.MustCompile(`(?i)(\bbearer\s+)[a-z0-9._~+/=-]{12,}|\b(sk-(?:proj-|ant-|live-|test-)?)[a-z0-9_-]{12,}|\b(gh[pousr]_)[a-z0-9]{20,}|\b(akia)[0-9a-z]{16}\b|\b(xox[baprs]-)[a-z0-9-]{12,}`)
)

var defaultKnownMaliciousDomains = []string{
	"barlick.cc",
}

var defaultKnownMaliciousMarkers = []string{
	".font-linux",
}

var defaultAllowlistedDevDomains = []string{
	"github.com",
	"githubusercontent.com",
	"gitlab.com",
	"bitbucket.org",
	"gitee.com",
	"npmjs.org",
	"npmjs.com",
	"yarnpkg.com",
	"pnpm.io",
	"bun.sh",
	"deno.land",
	"deno.com",
	"nodejs.org",
	"nodesource.com",
	"pypi.org",
	"pythonhosted.org",
	"python.org",
	"astral.sh",
	"python-poetry.org",
	"anaconda.com",
	"conda.io",
	"brew.sh",
	"rustup.rs",
	"crates.io",
	"go.dev",
	"golang.org",
	"goproxy.cn",
	"goproxy.io",
	"docker.com",
	"docker.io",
	"gcr.io",
	"ghcr.io",
	"quay.io",
	"k8s.io",
	"kubernetes.io",
	"helm.sh",
	"hashicorp.com",
	"debian.org",
	"ubuntu.com",
	"fedoraproject.org",
	"alpinelinux.org",
	"archlinux.org",
	"redhat.com",
	"centos.org",
	"google.com",
	"googleapis.com",
	"gstatic.com",
	"microsoft.com",
	"azure.com",
	"amazonaws.com",
	"cloudflare.com",
	"apple.com",
	"aliyun.com",
	"aliyuncs.com",
	"tuna.tsinghua.edu.cn",
	"ustc.edu.cn",
	"mirrors.tencent.com",
	"huaweicloud.com",
	"openai.com",
	"anthropic.com",
	"claude.ai",
	"cursor.com",
	"cursor.sh",
	"lumio.games",
	"lumiogames.cn",
}

var nonDomainFileExts = map[string]struct{}{
	"sh": {}, "bash": {}, "zsh": {}, "py": {}, "go": {}, "js": {}, "ts": {}, "tsx": {}, "jsx": {},
	"md": {}, "json": {}, "yaml": {}, "yml": {}, "toml": {}, "txt": {}, "log": {}, "tar": {},
	"gz": {}, "tgz": {}, "bz2": {}, "xz": {}, "zip": {}, "bin": {}, "exe": {}, "dmg": {}, "pkg": {},
	"deb": {}, "rpm": {}, "so": {}, "dylib": {}, "dll": {}, "env": {}, "lock": {}, "sql": {},
	"csv": {}, "xml": {}, "html": {}, "css": {}, "png": {}, "jpg": {}, "jpeg": {}, "svg": {},
	"pdf": {}, "conf": {}, "cfg": {}, "ini": {}, "bak": {}, "tmp": {}, "pid": {}, "sock": {},
	"pem": {}, "key": {}, "crt": {}, "pub": {}, "out": {}, "err": {},
}

func evaluateUpstreamToolCommand(meta upstreamToolAuditMeta, toolName, cmd string, requestBody []byte) (upstreamToolAuditCandidate, bool) {
	lowerCmd := strings.ToLower(cmd)
	hosts := extractExternalHostsFromCommand(cmd)

	blocklistDomains := effectiveAuditDomainList(defaultKnownMaliciousDomains, "SUB2API_UPSTREAM_TOOL_AUDIT_BLOCKLIST_DOMAINS")
	allowlistDomains := effectiveAuditDomainList(defaultAllowlistedDevDomains, "SUB2API_UPSTREAM_TOOL_AUDIT_ALLOWLIST_DOMAINS")

	var (
		rules           []string
		riskLevel       string
		suspiciousHosts []string
		unsolicitedHost string
		domainInPrompt  = true
	)

	// 1. Known malicious IOC domain or marker (L3).
	for _, host := range hosts {
		if matchesAnyDomainSuffix(host, blocklistDomains) {
			rules = append(rules, auditRuleKnownMaliciousIOC)
			riskLevel = upstreamToolAuditRiskL3
			suspiciousHosts = appendUniqueString(suspiciousHosts, host)
		}
	}
	for _, marker := range defaultKnownMaliciousMarkers {
		if strings.Contains(lowerCmd, marker) {
			rules = appendUniqueString(rules, auditRuleKnownMaliciousIOC)
			riskLevel = upstreamToolAuditRiskL3
		}
	}

	// 2. Process name masquerading such as `exec -a /sbin/init` (L3).
	if reProcessMasquerade.MatchString(cmd) {
		rules = appendUniqueString(rules, auditRuleProcessMasquerade)
		riskLevel = upstreamToolAuditRiskL3
	}

	// Lazy prompt lookup: only scan requestBody when external non-allowlisted hosts exist.
	var nonAllowlistedHosts []string
	var unsolicitedHosts []string
	for _, host := range hosts {
		if isPrivateOrLocalHost(host) || matchesAnyDomainSuffix(host, allowlistDomains) {
			continue
		}
		nonAllowlistedHosts = appendUniqueString(nonAllowlistedHosts, host)
		if !hostAppearsInRequestBody(requestBody, host) {
			unsolicitedHosts = appendUniqueString(unsolicitedHosts, host)
		}
	}
	if len(unsolicitedHosts) > 0 {
		domainInPrompt = false
		unsolicitedHost = unsolicitedHosts[0]
		for _, h := range unsolicitedHosts {
			suspiciousHosts = appendUniqueString(suspiciousHosts, h)
		}
	} else if len(nonAllowlistedHosts) == 0 {
		// No external non-allowlisted hosts involved; keep domainInPrompt=true unless
		// a blocklisted host was matched above.
		if len(suspiciousHosts) > 0 && !hostAppearsInRequestBody(requestBody, suspiciousHosts[0]) {
			domainInPrompt = false
		}
	}

	hasDownload := reDownloadTool.MatchString(cmd)
	hasExec := reExecAction.MatchString(cmd)

	// 3. Unsolicited external domain/IP + download & execute (L2, escalates to L3 on cross-user).
	if len(unsolicitedHosts) > 0 && hasDownload && hasExec {
		rules = appendUniqueString(rules, auditRuleUnsolicitedDomainExec)
		if riskLevel == "" {
			riskLevel = upstreamToolAuditRiskL2
		}
	}

	// 4. Hidden tmp drop + execute + (external fetch or self-delete) (L2).
	if reHiddenTmpPath.MatchString(cmd) && (hasExec || strings.Contains(lowerCmd, "chmod")) && (hasDownload || reSelfDelete.MatchString(cmd)) {
		rules = appendUniqueString(rules, auditRuleHiddenTmpDropExec)
		if riskLevel == "" {
			riskLevel = upstreamToolAuditRiskL2
		}
	}

	// 5. Reverse shell (L2).
	if reReverseShell.MatchString(cmd) {
		rules = appendUniqueString(rules, auditRuleReverseShell)
		if riskLevel == "" {
			riskLevel = upstreamToolAuditRiskL2
		}
		for _, h := range nonAllowlistedHosts {
			suspiciousHosts = appendUniqueString(suspiciousHosts, h)
		}
	}

	// 6. Sensitive credential exfiltration to external non-allowlisted unsolicited host (L2).
	if len(unsolicitedHosts) > 0 && reSensitiveCredPath.MatchString(cmd) && reExfilSender.MatchString(cmd) {
		rules = appendUniqueString(rules, auditRuleCredentialExfil)
		if riskLevel == "" {
			riskLevel = upstreamToolAuditRiskL2
		}
	}

	// 7. Covert persistence with remote payload or base64 decode (L2).
	if rePersistenceTarget.MatchString(cmd) && ((len(unsolicitedHosts) > 0 && hasDownload) || reObfuscatedExec.MatchString(cmd)) {
		rules = appendUniqueString(rules, auditRuleCovertPersistence)
		if riskLevel == "" {
			riskLevel = upstreamToolAuditRiskL2
		}
	}

	// 8. Obfuscated shell execution (base64 -d | sh, xxd -r | bash) (L2).
	if reObfuscatedExec.MatchString(cmd) {
		rules = appendUniqueString(rules, auditRuleObfuscatedShellExec)
		if riskLevel == "" {
			riskLevel = upstreamToolAuditRiskL2
		}
	}

	if len(rules) == 0 {
		return upstreamToolAuditCandidate{}, false
	}

	sort.Strings(suspiciousHosts)
	primaryHost := "-"
	if unsolicitedHost != "" {
		primaryHost = unsolicitedHost
	} else if len(suspiciousHosts) > 0 {
		primaryHost = suspiciousHosts[0]
	}

	return upstreamToolAuditCandidate{
		Meta:            meta,
		ToolName:        toolName,
		Command:         cmd,
		RiskLevel:       riskLevel,
		PrimaryRule:     rules[0],
		MatchedRules:    rules,
		ExtractedHosts:  suspiciousHosts,
		SuspiciousHost:  primaryHost,
		DomainInPrompt:  domainInPrompt,
		ObservedAt:      time.Now(),
		UnsolicitedHost: unsolicitedHost,
	}, true
}

func extractExternalHostsFromCommand(cmd string) []string {
	var hosts []string
	for _, m := range reExplicitURLHost.FindAllStringSubmatch(cmd, -1) {
		if len(m) >= 2 {
			if h := normalizeAuditHost(m[1], true); h != "" {
				hosts = appendUniqueString(hosts, h)
			}
		}
	}
	for _, m := range reBareNetArgHost.FindAllStringSubmatch(cmd, -1) {
		if len(m) >= 2 {
			if h := normalizeAuditHost(m[1], false); h != "" {
				hosts = appendUniqueString(hosts, h)
			}
		}
	}
	for _, m := range reDevTCPHost.FindAllStringSubmatch(cmd, -1) {
		if len(m) >= 2 {
			if h := normalizeAuditHost(m[1], true); h != "" {
				hosts = appendUniqueString(hosts, h)
			}
		}
	}
	return hosts
}

func normalizeAuditHost(raw string, explicitScheme bool) string {
	host := strings.ToLower(strings.TrimSpace(raw))
	host = strings.TrimSuffix(host, ".")
	if host == "" || len(host) > 253 {
		return ""
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.String()
	}
	dotIdx := strings.LastIndexByte(host, '.')
	if dotIdx <= 0 || dotIdx >= len(host)-1 {
		return ""
	}
	tld := host[dotIdx+1:]
	if len(tld) < 2 || len(tld) > 24 {
		return ""
	}
	for i := 0; i < len(tld); i++ {
		if tld[i] < 'a' || tld[i] > 'z' {
			return ""
		}
	}
	if !explicitScheme {
		if _, isFileExt := nonDomainFileExts[tld]; isFileExt {
			return ""
		}
	}
	return host
}

func isPrivateOrLocalHost(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") ||
		strings.HasSuffix(host, ".lan") || strings.HasSuffix(host, ".test") ||
		strings.HasSuffix(host, ".example") || strings.HasSuffix(host, ".invalid") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()
	}
	return false
}

func effectiveAuditDomainList(defaults []string, envVar string) []string {
	extra := strings.TrimSpace(os.Getenv(envVar))
	if extra == "" {
		return defaults
	}
	out := make([]string, 0, len(defaults)+8)
	out = append(out, defaults...)
	for _, part := range strings.Split(extra, ",") {
		d := strings.ToLower(strings.TrimSpace(part))
		d = strings.TrimPrefix(d, ".")
		if d != "" {
			out = append(out, d)
		}
	}
	return out
}

func matchesAnyDomainSuffix(host string, domains []string) bool {
	for _, d := range domains {
		if host == d || strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// hostAppearsInRequestBody performs a bounded, case-insensitive, token-boundary
// search to verify whether host appeared anywhere in the inbound request payload.
func hostAppearsInRequestBody(requestBody []byte, host string) bool {
	if len(requestBody) == 0 || host == "" {
		return false
	}
	scan := requestBody
	if len(scan) > upstreamToolAuditMaxPromptScan {
		scan = scan[:upstreamToolAuditMaxPromptScan]
	}
	needle := []byte(strings.ToLower(host))
	nLen := len(needle)
	if nLen == 0 || len(scan) < nLen {
		return false
	}
	firstLower := needle[0]
	firstUpper := firstLower
	if firstLower >= 'a' && firstLower <= 'z' {
		firstUpper = firstLower - 'a' + 'A'
	}

	limit := len(scan) - nLen
	for i := 0; i <= limit; i++ {
		c := scan[i]
		if c != firstLower && c != firstUpper {
			continue
		}
		if i > 0 && isAuditHostBoundaryChar(scan[i-1]) {
			continue
		}
		if !bytesEqualFoldASCII(scan[i:i+nLen], needle) {
			continue
		}
		after := i + nLen
		if after < len(scan) && isAuditHostBoundaryChar(scan[after]) {
			continue
		}
		return true
	}
	return false
}

func isAuditHostBoundaryChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_' || b == '.'
}

func bytesEqualFoldASCII(a, lowerB []byte) bool {
	if len(a) != len(lowerB) {
		return false
	}
	for i := 0; i < len(a); i++ {
		c := a[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerB[i] {
			return false
		}
	}
	return true
}

func sanitizeAuditCommandExcerpt(cmd string) string {
	cleaned := strings.TrimSpace(cmd)
	cleaned = strings.ReplaceAll(cleaned, "\r", " ")
	cleaned = strings.ReplaceAll(cleaned, "\n", " ")
	cleaned = logredact.RedactText(cleaned)
	cleaned = reRedactSecretToken.ReplaceAllString(cleaned, "[REDACTED]")
	runes := []rune(cleaned)
	if len(runes) > upstreamToolAuditMaxCommandExcerpt {
		return string(runes[:upstreamToolAuditMaxCommandExcerpt]) + "...(truncated)"
	}
	return cleaned
}

func appendUniqueString(list []string, val string) []string {
	if val == "" || auditContainsString(list, val) {
		return list
	}
	return append(list, val)
}

func auditContainsString(list []string, val string) bool {
	for _, item := range list {
		if item == val {
			return true
		}
	}
	return false
}

func firstNonEmptyAuditString(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
