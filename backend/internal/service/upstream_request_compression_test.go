//go:build unit

package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/stretchr/testify/require"
)

func buildLargeJSONPayload(repeat int) []byte {
	var buf bytes.Buffer
	buf.WriteString(`{"model":"gpt-6.2-sol","stream":true,"input":[`)
	for i := 0; i < repeat; i++ {
		if i > 0 {
			buf.WriteByte(',')
		}
		buf.WriteString(`{"role":"user","content":[{"type":"input_text","text":"function handleUpstreamRequest(ctx, req) { return fetch(ctx, req); }"}]}`)
	}
	buf.WriteString(`]}`)
	return buf.Bytes()
}

func TestAccountUpstreamRequestCompressionMode(t *testing.T) {
	tests := []struct {
		name    string
		account *Account
		want    string
	}{
		{
			name:    "nil account",
			account: nil,
			want:    UpstreamRequestCompressionOff,
		},
		{
			name: "default off for apikey",
			account: &Account{
				Platform: PlatformOpenAI,
				Type:     AccountTypeAPIKey,
			},
			want: UpstreamRequestCompressionOff,
		},
		{
			name: "zstd enabled for apikey",
			account: &Account{
				Platform: PlatformOpenAI,
				Type:     AccountTypeAPIKey,
				Extra: map[string]any{
					UpstreamRequestCompressionExtraKey: "ZSTD",
				},
			},
			want: UpstreamRequestCompressionZstd,
		},
		{
			name: "gzip enabled via nested platform map",
			account: &Account{
				Platform: PlatformAnthropic,
				Type:     AccountTypeAPIKey,
				Extra: map[string]any{
					PlatformAnthropic: map[string]any{
						UpstreamRequestCompressionExtraKey: "gzip",
					},
				},
			},
			want: UpstreamRequestCompressionGzip,
		},
		{
			name: "always disabled for oauth account",
			account: &Account{
				Platform: PlatformOpenAI,
				Type:     AccountTypeOAuth,
				Extra: map[string]any{
					UpstreamRequestCompressionExtraKey: "zstd",
				},
			},
			want: UpstreamRequestCompressionOff,
		},
		{
			name: "unknown value defaults to off",
			account: &Account{
				Platform: PlatformOpenAI,
				Type:     AccountTypeAPIKey,
				Extra: map[string]any{
					UpstreamRequestCompressionExtraKey: "br",
				},
			},
			want: UpstreamRequestCompressionOff,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, tt.account.UpstreamRequestCompressionMode())
		})
	}
}

func TestDoUpstreamRequestWithCompression_ZstdRoundTrip(t *testing.T) {
	resetUpstreamRequestCompressionCooldownsForTest()
	t.Cleanup(resetUpstreamRequestCompressionCooldownsForTest)

	plain := buildLargeJSONPayload(400) // ~45 KiB
	require.Greater(t, len(plain), minUpstreamRequestCompressionBytes)

	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://upstream.example/v1/responses", bytes.NewReader(plain))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")

	account := &Account{
		ID:       179,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Extra: map[string]any{
			UpstreamRequestCompressionExtraKey: UpstreamRequestCompressionZstd,
		},
	}

	var gotEncoding string
	var gotWire []byte
	var gotContentLength int64
	var gotGetBodyOK bool

	resp, err := doUpstreamRequestWithCompression(req, account, func(r *http.Request) (*http.Response, error) {
		gotEncoding = r.Header.Get("Content-Encoding")
		gotContentLength = r.ContentLength
		var readErr error
		gotWire, readErr = io.ReadAll(r.Body)
		require.NoError(t, readErr)
		if r.GetBody != nil {
			rc, gbErr := r.GetBody()
			require.NoError(t, gbErr)
			replay, replayErr := io.ReadAll(rc)
			_ = rc.Close()
			require.NoError(t, replayErr)
			gotGetBodyOK = bytes.Equal(gotWire, replay)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
		}, nil
	})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	_ = resp.Body.Close()

	require.Equal(t, UpstreamRequestCompressionZstd, gotEncoding)
	require.Equal(t, int64(len(gotWire)), gotContentLength)
	require.Less(t, len(gotWire), len(plain)/5, "expected significant zstd compression")
	require.True(t, gotGetBodyOK, "compressed request must preserve GetBody for retries")
	require.Empty(t, req.Header.Get("Content-Encoding"), "must not mutate original request headers")

	// Decode with strict 8 MiB window limit matching Sub2API's inbound bomb guard.
	dec, err := zstd.NewReader(bytes.NewReader(gotWire), zstd.WithDecoderMaxWindow(8<<20))
	require.NoError(t, err)
	defer dec.Close()
	decoded, err := io.ReadAll(dec)
	require.NoError(t, err)
	require.Equal(t, plain, decoded)
}

func TestDoUpstreamRequestWithCompression_GzipAndLowercaseContentType(t *testing.T) {
	resetUpstreamRequestCompressionCooldownsForTest()
	t.Cleanup(resetUpstreamRequestCompressionCooldownsForTest)

	plain := buildLargeJSONPayload(400)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://upstream.example/v1/messages", bytes.NewReader(plain))
	require.NoError(t, err)
	// Simulates Anthropic passthrough raw lowercase header casing.
	setHeaderRaw(req.Header, "content-type", "application/json")

	account := &Account{
		ID:       167,
		Platform: PlatformAnthropic,
		Type:     AccountTypeAPIKey,
		Extra: map[string]any{
			UpstreamRequestCompressionExtraKey: UpstreamRequestCompressionGzip,
		},
	}

	var gotEncoding string
	var gotWire []byte
	resp, err := doUpstreamRequestWithCompression(req, account, func(r *http.Request) (*http.Response, error) {
		gotEncoding = r.Header.Get("Content-Encoding")
		gotWire, _ = io.ReadAll(r.Body)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
		}, nil
	})
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, UpstreamRequestCompressionGzip, gotEncoding)

	gr, err := gzip.NewReader(bytes.NewReader(gotWire))
	require.NoError(t, err)
	decoded, err := io.ReadAll(gr)
	require.NoError(t, err)
	_ = gr.Close()
	require.Equal(t, plain, decoded)
}

func TestDoUpstreamRequestWithCompression_SkipsSmallNonJSONAndIncompressible(t *testing.T) {
	resetUpstreamRequestCompressionCooldownsForTest()
	t.Cleanup(resetUpstreamRequestCompressionCooldownsForTest)

	account := &Account{
		ID:       155,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Extra: map[string]any{
			UpstreamRequestCompressionExtraKey: UpstreamRequestCompressionZstd,
		},
	}

	t.Run("small json below 16KiB threshold", func(t *testing.T) {
		small := []byte(`{"model":"gpt-6.2-sol","input":"hi"}`)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://upstream.example/v1/responses", bytes.NewReader(small))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")

		var gotEncoding string
		resp, err := doUpstreamRequestWithCompression(req, account, func(r *http.Request) (*http.Response, error) {
			gotEncoding = r.Header.Get("Content-Encoding")
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		})
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Empty(t, gotEncoding)
	})

	t.Run("multipart form upload skipped", func(t *testing.T) {
		body := buildLargeJSONPayload(400)
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://upstream.example/v1/images/edits", bytes.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "multipart/form-data; boundary=abc")

		var gotEncoding string
		resp, err := doUpstreamRequestWithCompression(req, account, func(r *http.Request) (*http.Response, error) {
			gotEncoding = r.Header.Get("Content-Encoding")
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		})
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Empty(t, gotEncoding)
	})

	t.Run("incompressible random payload bails out to plaintext", func(t *testing.T) {
		randomBytes := make([]byte, 32<<10)
		_, err := rand.Read(randomBytes)
		require.NoError(t, err)
		incompressible := []byte(`{"data":"` + base64.StdEncoding.EncodeToString(randomBytes) + `"}`)

		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://upstream.example/v1/responses", bytes.NewReader(incompressible))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")

		var gotEncoding string
		var gotWire []byte
		resp, err := doUpstreamRequestWithCompression(req, account, func(r *http.Request) (*http.Response, error) {
			gotEncoding = r.Header.Get("Content-Encoding")
			gotWire, _ = io.ReadAll(r.Body)
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		})
		require.NoError(t, err)
		_ = resp.Body.Close()
		require.Empty(t, gotEncoding)
		require.Equal(t, incompressible, gotWire)
	})
}

func TestDoUpstreamRequestWithCompression_FallbackAndCooldownOn415AndDecode400(t *testing.T) {
	resetUpstreamRequestCompressionCooldownsForTest()
	t.Cleanup(resetUpstreamRequestCompressionCooldownsForTest)

	origNow := upstreamCompressionNowFunc
	t.Cleanup(func() { upstreamCompressionNowFunc = origNow })
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	upstreamCompressionNowFunc = func() time.Time { return now }

	plain := buildLargeJSONPayload(400)

	cases := []struct {
		name       string
		accountID  int64
		statusCode int
		errBody    string
	}{
		{
			name:       "415 unsupported media type triggers fallback",
			accountID:  501,
			statusCode: http.StatusUnsupportedMediaType,
			errBody:    `{"error":"unsupported media type"}`,
		},
		{
			name:       "400 decode failure triggers fallback",
			accountID:  502,
			statusCode: http.StatusBadRequest,
			errBody:    `{"error":{"message":"Failed to read request body: invalid zstd"}}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			account := &Account{
				ID:       tc.accountID,
				Platform: PlatformOpenAI,
				Type:     AccountTypeAPIKey,
				Extra: map[string]any{
					UpstreamRequestCompressionExtraKey: UpstreamRequestCompressionZstd,
				},
			}

			var attempts []string
			req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://upstream.example/v1/responses", bytes.NewReader(plain))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")

			resp, err := doUpstreamRequestWithCompression(req, account, func(r *http.Request) (*http.Response, error) {
				enc := r.Header.Get("Content-Encoding")
				attempts = append(attempts, enc)
				body, _ := io.ReadAll(r.Body)
				if enc == UpstreamRequestCompressionZstd {
					return &http.Response{
						StatusCode: tc.statusCode,
						Body:       io.NopCloser(strings.NewReader(tc.errBody)),
					}, nil
				}
				require.Equal(t, plain, body)
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(strings.NewReader(`{"recovered":true}`)),
				}, nil
			})
			require.NoError(t, err)
			require.Equal(t, http.StatusOK, resp.StatusCode)
			_ = resp.Body.Close()
			require.Equal(t, []string{UpstreamRequestCompressionZstd, ""}, attempts)

			// Subsequent request within cooldown window skips compression immediately.
			attempts = nil
			req2, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://upstream.example/v1/responses", bytes.NewReader(plain))
			require.NoError(t, err)
			req2.Header.Set("Content-Type", "application/json")
			resp2, err := doUpstreamRequestWithCompression(req2, account, func(r *http.Request) (*http.Response, error) {
				attempts = append(attempts, r.Header.Get("Content-Encoding"))
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
			})
			require.NoError(t, err)
			_ = resp2.Body.Close()
			require.Equal(t, []string{""}, attempts)

			// After cooldown expires, compression resumes.
			now = now.Add(upstreamCompressionFallbackCooldown + time.Second)
			attempts = nil
			req3, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://upstream.example/v1/responses", bytes.NewReader(plain))
			require.NoError(t, err)
			req3.Header.Set("Content-Type", "application/json")
			resp3, err := doUpstreamRequestWithCompression(req3, account, func(r *http.Request) (*http.Response, error) {
				attempts = append(attempts, r.Header.Get("Content-Encoding"))
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
			})
			require.NoError(t, err)
			_ = resp3.Body.Close()
			require.Equal(t, []string{UpstreamRequestCompressionZstd}, attempts)
		})
	}
}

func TestDoUpstreamRequestWithCompression_Normal400PreservesBodyWithoutFallback(t *testing.T) {
	resetUpstreamRequestCompressionCooldownsForTest()
	t.Cleanup(resetUpstreamRequestCompressionCooldownsForTest)

	plain := buildLargeJSONPayload(400)
	account := &Account{
		ID:       503,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Extra: map[string]any{
			UpstreamRequestCompressionExtraKey: UpstreamRequestCompressionZstd,
		},
	}

	const businessErr = `{"error":{"type":"invalid_request_error","message":"The input exceeds the model's context window"}}`
	callCount := 0
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://upstream.example/v1/responses", bytes.NewReader(plain))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")

	resp, err := doUpstreamRequestWithCompression(req, account, func(r *http.Request) (*http.Response, error) {
		callCount++
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Body:       io.NopCloser(strings.NewReader(businessErr)),
		}, nil
	})
	require.NoError(t, err)
	require.Equal(t, 1, callCount, "normal business 400 must not trigger plaintext retry")
	require.Equal(t, http.StatusBadRequest, resp.StatusCode)
	gotBody, readErr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	require.NoError(t, readErr)
	require.Equal(t, businessErr, string(gotBody))
	require.False(t, isUpstreamRequestCompressionInCooldown(account.ID, UpstreamRequestCompressionZstd, time.Now()))
}

func TestDoUpstreamRequestWithCompression_ConcurrentSafe(t *testing.T) {
	resetUpstreamRequestCompressionCooldownsForTest()
	t.Cleanup(resetUpstreamRequestCompressionCooldownsForTest)

	plain := buildLargeJSONPayload(300)
	account := &Account{
		ID:       504,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Extra: map[string]any{
			UpstreamRequestCompressionExtraKey: UpstreamRequestCompressionZstd,
		},
	}

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://upstream.example/v1/responses", bytes.NewReader(plain))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			resp, err := doUpstreamRequestWithCompression(req, account, func(r *http.Request) (*http.Response, error) {
				require.Equal(t, UpstreamRequestCompressionZstd, r.Header.Get("Content-Encoding"))
				wire, readErr := io.ReadAll(r.Body)
				require.NoError(t, readErr)
				dec, decErr := zstd.NewReader(bytes.NewReader(wire))
				require.NoError(t, decErr)
				defer dec.Close()
				out, outErr := io.ReadAll(dec)
				require.NoError(t, outErr)
				require.Equal(t, plain, out)
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
			})
			require.NoError(t, err)
			_ = resp.Body.Close()
		}()
	}
	wg.Wait()
}
