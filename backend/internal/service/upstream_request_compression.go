package service

import (
	"bytes"
	"compress/gzip"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"
)

const (
	// UpstreamRequestCompressionExtraKey configures optional request-body compression
	// when forwarding JSON payloads to upstream API-key gateways (e.g. another Sub2API).
	// Valid values: "" / "off" (default), "zstd", "gzip".
	UpstreamRequestCompressionExtraKey = "upstream_request_compression"

	UpstreamRequestCompressionOff  = ""
	UpstreamRequestCompressionZstd = "zstd"
	UpstreamRequestCompressionGzip = "gzip"

	// minUpstreamRequestCompressionBytes skips compression for small payloads where
	// framing/CPU cost outweighs any bandwidth savings.
	minUpstreamRequestCompressionBytes = 16 << 10 // 16 KiB

	// upstreamRequestZstdWindowSize keeps per-encoder memory small (~256 KiB) and stays
	// well below Sub2API's 8 MiB inbound decompression-bomb window limit.
	upstreamRequestZstdWindowSize = 128 << 10 // 128 KiB

	// upstreamCompressionFallbackPeekLimit caps how much of an upstream 400 response body
	// we inspect when checking whether the upstream rejected Content-Encoding.
	upstreamCompressionFallbackPeekLimit = 4096

	// upstreamCompressionFallbackCooldown temporarily disables compression for an account
	// after an upstream rejects compressed request bodies.
	upstreamCompressionFallbackCooldown = 30 * time.Minute
)

var (
	upstreamZstdEncoderPool = sync.Pool{
		New: func() any {
			enc, err := zstd.NewWriter(
				nil,
				zstd.WithEncoderLevel(zstd.SpeedFastest),
				zstd.WithEncoderConcurrency(1),
				zstd.WithWindowSize(upstreamRequestZstdWindowSize),
			)
			if err != nil {
				return nil
			}
			return enc
		},
	}

	upstreamGzipWriterPool = sync.Pool{
		New: func() any {
			w, err := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
			if err != nil {
				return nil
			}
			return w
		},
	}

	upstreamCompressionCooldownMu sync.RWMutex
	upstreamCompressionCooldowns  = make(map[upstreamCompressionCooldownKey]time.Time)

	upstreamCompressionNowFunc = time.Now
)

type upstreamCompressionCooldownKey struct {
	accountID int64
	mode      string
}

type restoredReadCloser struct {
	io.Reader
	io.Closer
}

func normalizeUpstreamRequestCompressionMode(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case UpstreamRequestCompressionZstd:
		return UpstreamRequestCompressionZstd
	case UpstreamRequestCompressionGzip, "x-gzip":
		return UpstreamRequestCompressionGzip
	default:
		return UpstreamRequestCompressionOff
	}
}

// UpstreamRequestCompressionMode returns the opted-in outbound request-body
// compression mode for an API-key account. Defaults to off for all accounts and
// is always disabled for non-API-key (OAuth/SetupToken) accounts to preserve
// native client protocol fingerprints.
func (a *Account) UpstreamRequestCompressionMode() string {
	if a == nil || a.Type != AccountTypeAPIKey || a.Extra == nil {
		return UpstreamRequestCompressionOff
	}
	if mode, ok := stringOverrideFromMap(a.Extra, UpstreamRequestCompressionExtraKey); ok {
		return normalizeUpstreamRequestCompressionMode(mode)
	}
	if platformCfg, ok := a.Extra[a.Platform].(map[string]any); ok {
		if mode, ok := stringOverrideFromMap(platformCfg, UpstreamRequestCompressionExtraKey); ok {
			return normalizeUpstreamRequestCompressionMode(mode)
		}
	}
	return UpstreamRequestCompressionOff
}

func isUpstreamRequestCompressionInCooldown(accountID int64, mode string, now time.Time) bool {
	if accountID <= 0 || mode == "" {
		return false
	}
	key := upstreamCompressionCooldownKey{accountID: accountID, mode: mode}
	upstreamCompressionCooldownMu.RLock()
	until, exists := upstreamCompressionCooldowns[key]
	upstreamCompressionCooldownMu.RUnlock()
	if !exists {
		return false
	}
	if now.Before(until) {
		return true
	}
	upstreamCompressionCooldownMu.Lock()
	if cur, ok := upstreamCompressionCooldowns[key]; ok && !now.Before(cur) {
		delete(upstreamCompressionCooldowns, key)
	}
	upstreamCompressionCooldownMu.Unlock()
	return false
}

func markUpstreamRequestCompressionCooldown(accountID int64, mode string, now time.Time) {
	if accountID <= 0 || mode == "" {
		return
	}
	key := upstreamCompressionCooldownKey{accountID: accountID, mode: mode}
	upstreamCompressionCooldownMu.Lock()
	upstreamCompressionCooldowns[key] = now.Add(upstreamCompressionFallbackCooldown)
	upstreamCompressionCooldownMu.Unlock()
}

func resetUpstreamRequestCompressionCooldownsForTest() {
	upstreamCompressionCooldownMu.Lock()
	clear(upstreamCompressionCooldowns)
	upstreamCompressionCooldownMu.Unlock()
}

func compressUpstreamRequestPayload(mode string, plain []byte) ([]byte, bool) {
	if len(plain) < minUpstreamRequestCompressionBytes {
		return nil, false
	}
	var compressed []byte
	switch mode {
	case UpstreamRequestCompressionZstd:
		enc, _ := upstreamZstdEncoderPool.Get().(*zstd.Encoder)
		if enc == nil {
			return nil, false
		}
		dstCap := len(plain) / 4
		if dstCap < 1024 {
			dstCap = 1024
		}
		compressed = enc.EncodeAll(plain, make([]byte, 0, dstCap))
		upstreamZstdEncoderPool.Put(enc)
	case UpstreamRequestCompressionGzip:
		gw, _ := upstreamGzipWriterPool.Get().(*gzip.Writer)
		if gw == nil {
			return nil, false
		}
		var buf bytes.Buffer
		buf.Grow(len(plain) / 4)
		gw.Reset(&buf)
		_, writeErr := gw.Write(plain)
		closeErr := gw.Close()
		gw.Reset(io.Discard)
		upstreamGzipWriterPool.Put(gw)
		if writeErr != nil || closeErr != nil {
			return nil, false
		}
		compressed = buf.Bytes()
	default:
		return nil, false
	}
	// Bail out if payload is incompressible (e.g. mostly base64 images) so we do not
	// pay compression/decompression CPU for <10% savings.
	if len(compressed) == 0 || len(compressed) >= (len(plain)*9)/10 {
		return nil, false
	}
	return compressed, true
}

func cloneRequestWithBytesBody(req *http.Request, payload []byte) *http.Request {
	cloned := req.Clone(req.Context())
	cloned.Body = io.NopCloser(bytes.NewReader(payload))
	cloned.ContentLength = int64(len(payload))
	cloned.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(payload)), nil
	}
	return cloned
}

func isUpstreamCompressionEligibleRequest(req *http.Request) bool {
	if req == nil || req.Body == nil || req.GetBody == nil {
		return false
	}
	switch req.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
	default:
		return false
	}
	if req.ContentLength >= 0 && req.ContentLength < minUpstreamRequestCompressionBytes {
		return false
	}
	if strings.TrimSpace(getHeaderRaw(req.Header, "content-encoding")) != "" {
		return false
	}
	ct := strings.ToLower(strings.TrimSpace(getHeaderRaw(req.Header, "content-type")))
	return strings.Contains(ct, "application/json")
}

func isUpstreamCompressionRejectionBody(body []byte) bool {
	if len(body) == 0 {
		return false
	}
	lower := strings.ToLower(string(body))
	for _, needle := range []string{
		"content-encoding",
		"unsupported encoding",
		"unsupported content-encoding",
		"unsupported media",
		"magic number",
		"invalid zstd",
		"invalid gzip",
		"failed to read request body",
		"failed to parse request body",
		"invalid character '('",
		`invalid character '\x28'`,
		`invalid character '\x1f'`,
		"corrupt input",
	} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

// doUpstreamRequestWithCompression optionally compresses large JSON request bodies
// for opted-in API-key accounts and transparently falls back to plaintext (with a
// 30-minute per-account cooldown) if the upstream rejects Content-Encoding.
func doUpstreamRequestWithCompression(
	req *http.Request,
	account *Account,
	do func(*http.Request) (*http.Response, error),
) (*http.Response, error) {
	mode := account.UpstreamRequestCompressionMode()
	if mode == UpstreamRequestCompressionOff || !isUpstreamCompressionEligibleRequest(req) {
		return do(req)
	}
	now := upstreamCompressionNowFunc()
	if isUpstreamRequestCompressionInCooldown(account.ID, mode, now) {
		return do(req)
	}

	bodyReader, err := req.GetBody()
	if err != nil {
		return do(req)
	}
	plain, readErr := io.ReadAll(bodyReader)
	_ = bodyReader.Close()
	if readErr != nil || len(plain) < minUpstreamRequestCompressionBytes {
		return do(req)
	}

	compressed, ok := compressUpstreamRequestPayload(mode, plain)
	if !ok {
		return do(req)
	}

	compressedReq := cloneRequestWithBytesBody(req, compressed)
	deleteHeaderAllForms(compressedReq.Header, "content-encoding")
	compressedReq.Header.Set("Content-Encoding", mode)

	resp, err := do(compressedReq)
	if err != nil || resp == nil {
		return resp, err
	}
	if resp.StatusCode != http.StatusUnsupportedMediaType && resp.StatusCode != http.StatusBadRequest {
		return resp, nil
	}

	shouldFallback := resp.StatusCode == http.StatusUnsupportedMediaType
	var peeked []byte
	if !shouldFallback && resp.Body != nil {
		peeked, _ = io.ReadAll(io.LimitReader(resp.Body, upstreamCompressionFallbackPeekLimit))
		shouldFallback = isUpstreamCompressionRejectionBody(peeked)
	}
	if !shouldFallback {
		if resp.Body != nil {
			resp.Body = &restoredReadCloser{
				Reader: io.MultiReader(bytes.NewReader(peeked), resp.Body),
				Closer: resp.Body,
			}
		}
		return resp, nil
	}

	if resp.Body != nil {
		_ = resp.Body.Close()
	}
	markUpstreamRequestCompressionCooldown(account.ID, mode, upstreamCompressionNowFunc())
	slog.Warn(
		"upstream_request_compression_fallback",
		"account_id", account.ID,
		"encoding", mode,
		"status_code", resp.StatusCode,
		"plain_bytes", len(plain),
		"compressed_bytes", len(compressed),
		"cooldown", upstreamCompressionFallbackCooldown.String(),
	)

	if req.Context().Err() != nil {
		return nil, req.Context().Err()
	}
	plainReq := cloneRequestWithBytesBody(req, plain)
	deleteHeaderAllForms(plainReq.Header, "content-encoding")
	return do(plainReq)
}
