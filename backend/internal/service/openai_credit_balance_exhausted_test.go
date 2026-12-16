//go:build unit

package service

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/model"
	coderws "github.com/coder/websocket"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const testCreditExhaustedBody = `{"error":{"code":"credit_balance_exhausted","message":"You have no credits remaining. Add credits to continue using the API at https://platform.openai.com/settings/organization/billing/.","param":null,"type":"insufficient_quota"}}`

func TestOpenAIAPIKeyCreditBalanceExhausted_AccountState(t *testing.T) {
	tests := []struct {
		name        string
		accountType string
		statusCode  int
		credentials map[string]any
		body        string
		wantBlocked bool
		wantTemp    bool
	}{
		{
			name:        "ordinary api_key 429 credit_balance_exhausted",
			accountType: AccountTypeAPIKey,
			statusCode:  http.StatusTooManyRequests,
			body:        testCreditExhaustedBody,
			wantBlocked: true,
		},
		{
			name:        "pool_mode api_key 429 credit_balance_exhausted disables account",
			accountType: AccountTypeAPIKey,
			statusCode:  http.StatusTooManyRequests,
			credentials: map[string]any{"pool_mode": true},
			body:        testCreditExhaustedBody,
			wantBlocked: true,
		},
		{
			name:        "pool_mode api_key 400 credit_balance_exhausted disables account",
			accountType: AccountTypeAPIKey,
			statusCode:  http.StatusBadRequest,
			credentials: map[string]any{"pool_mode": true},
			body:        testCreditExhaustedBody,
			wantBlocked: true,
		},
		{
			name:        "pool_mode api_key 402 billing_hard_limit_reached disables account",
			accountType: AccountTypeAPIKey,
			statusCode:  http.StatusPaymentRequired,
			credentials: map[string]any{"pool_mode": true},
			body:        `{"error":{"code":"billing_hard_limit_reached","message":"Billing hard limit has been reached","type":"insufficient_quota"}}`,
			wantBlocked: true,
		},
		{
			name:        "pool_mode api_key 429 insufficient_quota disables account",
			accountType: AccountTypeAPIKey,
			statusCode:  http.StatusTooManyRequests,
			credentials: map[string]any{"pool_mode": true},
			body:        `{"error":{"code":"insufficient_quota","message":"You exceeded your current quota","type":"insufficient_quota"}}`,
			wantBlocked: true,
		},
		{
			name:        "custom error codes excluding 429 skips disabling",
			accountType: AccountTypeAPIKey,
			statusCode:  http.StatusTooManyRequests,
			credentials: map[string]any{
				"custom_error_codes_enabled": true,
				"custom_error_codes":         []any{float64(http.StatusUnauthorized)},
			},
			body:        testCreditExhaustedBody,
			wantBlocked: false,
		},
		{
			name:        "pool_mode custom error codes including 429 disables account",
			accountType: AccountTypeAPIKey,
			statusCode:  http.StatusTooManyRequests,
			credentials: map[string]any{
				"pool_mode":                  true,
				"custom_error_codes_enabled": true,
				"custom_error_codes":         []any{float64(http.StatusTooManyRequests)},
			},
			body:        testCreditExhaustedBody,
			wantBlocked: true,
		},
		{
			name:        "temp unschedulable rule takes precedence over permanent disable",
			accountType: AccountTypeAPIKey,
			statusCode:  http.StatusTooManyRequests,
			credentials: map[string]any{
				"temp_unschedulable_enabled": true,
				"temp_unschedulable_rules": []any{map[string]any{
					"error_code":       float64(http.StatusTooManyRequests),
					"keywords":         []any{"no credits remaining"},
					"duration_minutes": float64(30),
					"description":      "wait for top-up",
					"scope":            TempUnschedScopeAccount,
				}},
			},
			body:        testCreditExhaustedBody,
			wantBlocked: true,
			wantTemp:    true,
		},
		{
			name:        "pool_mode normal rate_limit_exceeded does not disable",
			accountType: AccountTypeAPIKey,
			statusCode:  http.StatusTooManyRequests,
			credentials: map[string]any{"pool_mode": true},
			body:        `{"error":{"code":"rate_limit_exceeded","message":"Rate limit reached"}}`,
			wantBlocked: false,
		},
		{
			name:        "oauth account is not permanently disabled by credit_balance_exhausted",
			accountType: AccountTypeOAuth,
			statusCode:  http.StatusTooManyRequests,
			credentials: map[string]any{"pool_mode": true},
			body:        testCreditExhaustedBody,
			wantBlocked: false,
		},
		{
			name:        "echoed prompt text in 400 invalid_request_error does not trigger credit exhaustion",
			accountType: AccountTypeAPIKey,
			statusCode:  http.StatusBadRequest,
			credentials: map[string]any{"pool_mode": true},
			body:        `{"error":{"type":"invalid_request_error","code":"invalid_value","message":"prompt mentioned credit_balance_exhausted"}}`,
			wantBlocked: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &openAIAuthPolicyAccountRepo{}
			rateLimits := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
			gateway := &OpenAIGatewayService{rateLimitService: rateLimits}
			rateLimits.SetAccountRuntimeBlocker(gateway)

			account := &Account{
				ID:          42,
				Platform:    PlatformOpenAI,
				Type:        tt.accountType,
				Credentials: tt.credentials,
			}
			shouldDisable := gateway.handleOpenAIAccountUpstreamError(context.Background(), account, tt.statusCode, nil, []byte(tt.body), "gpt-5")
			require.Equal(t, tt.wantBlocked, shouldDisable)
			require.Equal(t, tt.wantBlocked, gateway.isOpenAIAccountRuntimeBlocked(account))
			if tt.wantBlocked && !tt.wantTemp {
				require.Equal(t, 1, repo.setErrorCalls)
			} else {
				require.Zero(t, repo.setErrorCalls)
			}
			if tt.wantTemp {
				require.Equal(t, 1, repo.tempCalls)
			} else {
				require.Zero(t, repo.tempCalls)
			}
		})
	}
}

func TestOpenAIAPIKeyCreditBalanceExhausted_HTTPFailoverAcross429_400_402(t *testing.T) {
	gin.SetMode(gin.TestMode)

	for _, passthrough := range []bool{false, true} {
		mode := "native"
		if passthrough {
			mode = "passthrough"
		}
		for _, statusCode := range []int{http.StatusTooManyRequests, http.StatusBadRequest, http.StatusPaymentRequired} {
			t.Run(mode+"_"+http.StatusText(statusCode), func(t *testing.T) {
				repo := &openAIStream403AccountRepo{}
				svc := &OpenAIGatewayService{
					cfg:              &config.Config{},
					rateLimitService: &RateLimitService{accountRepo: repo},
					httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
						StatusCode: statusCode,
						Header:     http.Header{"Content-Type": []string{"application/json"}, "Retry-After": []string{"120"}},
						Body:       io.NopCloser(strings.NewReader(testCreditExhaustedBody)),
					}},
				}
				account := &Account{
					ID: 101, Name: "openai-apikey-pool", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
					Credentials: map[string]any{
						"api_key":                      "sk-test",
						"pool_mode":                    true,
						"pool_mode_retry_status_codes": []any{float64(http.StatusTooManyRequests), float64(http.StatusBadRequest), float64(http.StatusPaymentRequired)},
					},
					Status:      StatusActive,
					Schedulable: true,
				}
				if passthrough {
					account.Extra = map[string]any{"openai_passthrough": true}
				}

				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewReader(nil))

				// Even with a broad passthrough rule, credit exhaustion must failover and never leak.
				ruleSvc := &ErrorPassthroughService{}
				ruleSvc.setLocalCache([]*model.ErrorPassthroughRule{{
					ID:              1,
					Name:            "match-all-400-429",
					Enabled:         true,
					Priority:        1,
					ErrorCodes:      []int{http.StatusBadRequest, http.StatusPaymentRequired, http.StatusTooManyRequests},
					Keywords:        []string{"credit_balance_exhausted"},
					MatchMode:       model.MatchModeAny,
					Platforms:       []string{PlatformOpenAI},
					PassthroughCode: true,
					PassthroughBody: true,
				}})
				BindErrorPassthroughService(c, ruleSvc)

				_, err := svc.Forward(context.Background(), c, account, []byte(`{"model":"gpt-5","input":"hi"}`))
				var failoverErr *UpstreamFailoverError
				require.ErrorAs(t, err, &failoverErr)
				require.True(t, failoverErr.IsCredentialFailure())
				require.Equal(t, GatewayFailureReason("credit_balance_exhausted"), failoverErr.Reason)
				require.False(t, failoverErr.RetryableOnSameAccount)
				require.Equal(t, http.StatusBadGateway, failoverErr.ClientStatusCode)
				require.Equal(t, openAIUpstreamAccessUnavailableClientMessage, failoverErr.ClientMessage)
				require.False(t, c.Writer.Written(), "failover must not commit response to client")
				require.Equal(t, 1, repo.setErrorCalls)
			})
		}
	}
}

func TestOpenAIAPIKeyCreditBalanceExhausted_DirectErrorHandlersSanitize402AndCredits(t *testing.T) {
	gin.SetMode(gin.TestMode)

	account := &Account{
		ID: 102, Name: "openai-apikey", Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
		Credentials: map[string]any{
			"api_key":                    "sk-test",
			"custom_error_codes_enabled": true,
			"custom_error_codes":         []any{float64(http.StatusUnauthorized)},
		},
	}

	t.Run("handleErrorResponse_402_hides_billing_message", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		resp := &http.Response{
			StatusCode: http.StatusPaymentRequired,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"Your account balance is depleted"}}`)),
		}
		_, err := svc.handleErrorResponse(context.Background(), resp, c, account, nil)
		require.Error(t, err)
		require.Equal(t, http.StatusBadGateway, rec.Code)
		require.NotContains(t, strings.ToLower(rec.Body.String()), "balance")
		require.NotContains(t, strings.ToLower(rec.Body.String()), "payment")
	})

	t.Run("handleErrorResponsePassthrough_402_maps_to_502", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		resp := &http.Response{
			StatusCode: http.StatusPaymentRequired,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
		}
		err := svc.handleErrorResponsePassthrough(context.Background(), resp, c, account, nil, []byte(testCreditExhaustedBody))
		require.Error(t, err)
		require.Equal(t, http.StatusBadGateway, rec.Code)
		require.NotContains(t, rec.Body.String(), "credit_balance_exhausted")
		require.NotContains(t, rec.Body.String(), "Add credits")
	})

	t.Run("handleCompatErrorResponse_credit_exhausted_hides_details", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil)
		svc := &OpenAIGatewayService{cfg: &config.Config{}}
		resp := &http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(testCreditExhaustedBody)),
		}
		_, err := svc.handleCompatErrorResponse(resp, c, account, writeChatCompletionsError)
		require.Error(t, err)
		require.Equal(t, http.StatusBadGateway, rec.Code)
		require.NotContains(t, rec.Body.String(), "credit_balance_exhausted")
		require.NotContains(t, rec.Body.String(), "credits remaining")
	})
}

func TestOpenAIAPIKeyCreditBalanceExhausted_ResponsesStream(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const upstreamError = `{"code":"credit_balance_exhausted","message":"You have no credits remaining. Add credits to continue using the API at https://platform.openai.com/settings/organization/billing/.","param":null,"type":"insufficient_quota"}`
	const errorEvent = "event: error\ndata: " + `{"error":` + upstreamError + `,"sequence_number":2,"type":"error"}` + "\n\n"
	const failedEvent = "event: response.failed\ndata: " + `{"type":"response.failed","sequence_number":3,"response":{"id":"resp_credits","status":"failed","output":[],"error":` + upstreamError + `}}` + "\n\n"
	const lifecycleEvents = "event: response.created\ndata: " +
		`{"type":"response.created","sequence_number":0,"response":{"id":"resp_credits","status":"in_progress","output":[],"error":null}}` + "\n\n" +
		"event: response.in_progress\ndata: " +
		`{"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_credits","status":"in_progress","output":[],"error":null}}` + "\n\n"
	const partialOutput = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n"
	const multilineCredit = "event: error\ndata: {\n" +
		`data: "type":"error","code":"credit_balance_exhausted",` + "\n" +
		`data: "error":"private billing message","billing_url":"https://private.billing.example"}` + "\n\n"

	for _, passthrough := range []bool{false, true} {
		mode := "native"
		if passthrough {
			mode = "passthrough"
		}
		t.Run(mode, func(t *testing.T) {
			cases := []struct {
				name       string
				stream     string
				wantReplay bool
			}{
				{name: "bare_error_before_output", stream: errorEvent, wantReplay: true},
				{name: "top_level_error_before_output", stream: "event: error\ndata: " + `{"type":"error","code":"credit_balance_exhausted","message":"You have no credits remaining."}` + "\n\n", wantReplay: true},
				{name: "response_failed_before_output", stream: failedEvent, wantReplay: true},
				{name: "lifecycle_then_error_then_failed", stream: lifecycleEvents + errorEvent + failedEvent, wantReplay: true},
				{name: "multiline_credit_before_output", stream: multilineCredit, wantReplay: true},
				{name: "bare_error_after_output", stream: partialOutput + errorEvent},
				{name: "top_level_error_after_output", stream: partialOutput + "event: error\ndata: " + `{"type":"error","status":429,"code":"credit_balance_exhausted","message":"You have no credits remaining."}` + "\n\n"},
				{name: "response_failed_after_output", stream: partialOutput + failedEvent},
				{name: "paired_errors_after_output", stream: partialOutput + errorEvent + failedEvent},
				{name: "multiline_credit_after_output", stream: partialOutput + multilineCredit},
			}
			for _, tt := range cases {
				t.Run(tt.name, func(t *testing.T) {
					repo := &openAIStream403AccountRepo{}
					svc := &OpenAIGatewayService{
						cfg:              &config.Config{},
						toolCorrector:    NewCodexToolCorrector(),
						rateLimitService: &RateLimitService{accountRepo: repo},
					}
					account := &Account{
						ID: 42, Platform: PlatformOpenAI, Type: AccountTypeAPIKey,
						Credentials: map[string]any{
							"pool_mode":                    true,
							"pool_mode_retry_status_codes": []any{float64(http.StatusTooManyRequests)},
						},
					}
					rec := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(rec)
					c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
					resp := &http.Response{
						StatusCode: http.StatusOK,
						Header:     http.Header{"Content-Type": []string{"text/event-stream"}, "X-Request-Id": []string{"req_credits"}},
						Body:       io.NopCloser(strings.NewReader(tt.stream)),
					}

					var err error
					if passthrough {
						_, err = svc.handleStreamingResponsePassthrough(context.Background(), resp, c, account, time.Now(), "gpt-5", "gpt-5")
					} else {
						_, err = svc.handleStreamingResponseWithReasoning(context.Background(), resp, c, account, time.Now(), "gpt-5", "gpt-5", "")
					}

					require.Equal(t, 1, repo.setErrorCalls, "exhausted API key must be marked error exactly once")
					if tt.wantReplay {
						var failoverErr *UpstreamFailoverError
						require.ErrorAs(t, err, &failoverErr)
						require.Equal(t, GatewayFailureReason("credit_balance_exhausted"), failoverErr.Reason)
						require.False(t, failoverErr.RetryableOnSameAccount)
						require.Equal(t, http.StatusBadGateway, failoverErr.ClientStatusCode)
						require.False(t, c.Writer.Written(), "pre-output failover must write nothing to client")
					} else {
						out := rec.Body.String()
						require.NotContains(t, out, "credit_balance_exhausted")
						require.NotContains(t, out, "insufficient_quota")
						require.NotContains(t, out, "no credits remaining")
						require.NotContains(t, out, "private billing")
						require.Contains(t, out, "response.failed")
						require.Contains(t, out, openAIUpstreamAccessUnavailableClientMessage)
					}
				})
			}
		})
	}
}

func TestOpenAIAPIKeyCreditBalanceExhausted_NonStreamingSSEToJSON(t *testing.T) {
	gin.SetMode(gin.TestMode)
	bareErr := sseTerminalBody("error", `{"type":"error","error":{"code":"credit_balance_exhausted","type":"insufficient_quota","message":"You have no credits remaining."}}`)

	for _, passthrough := range []bool{false, true} {
		name := "native"
		if passthrough {
			name = "passthrough"
		}
		t.Run(name, func(t *testing.T) {
			repo := &openAIStream403AccountRepo{}
			svc := &OpenAIGatewayService{
				cfg:              &config.Config{},
				rateLimitService: &RateLimitService{accountRepo: repo},
			}
			account := newNonStreamingFailoverAccount()
			c, rec := newNonStreamingFailoverContext(t)

			var err error
			if passthrough {
				_, err = svc.handlePassthroughSSEToJSON(newNonStreamingSSEResponse(), c, account, bareErr, "gpt-5", "gpt-5")
			} else {
				_, err = svc.handleSSEToJSON(newNonStreamingSSEResponse(), c, account, bareErr, "gpt-5", "gpt-5")
			}

			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr)
			require.Equal(t, GatewayFailureReason("credit_balance_exhausted"), failoverErr.Reason)
			require.False(t, failoverErr.RetryableOnSameAccount)
			require.False(t, c.Writer.Written())
			require.Empty(t, rec.Body.String())
			require.Equal(t, 1, repo.setErrorCalls)
		})
	}
}

func TestOpenAIAPIKeyCreditBalanceExhausted_CompatAndRawChat(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const creditSSE = "event: error\ndata: " + `{"type":"error","error":{"code":"credit_balance_exhausted","type":"insufficient_quota","message":"You have no credits remaining."}}` + "\n\n"
	const createdAndCreditSSE = "event: response.created\ndata: " + `{"type":"response.created","response":{"id":"resp_1","model":"gpt-5","status":"in_progress"}}` + "\n\n" + creditSSE
	const createdDeltaAndCreditSSE = "event: response.created\ndata: " + `{"type":"response.created","response":{"id":"resp_1","model":"gpt-5","status":"in_progress"}}` + "\n\n" +
		"event: response.output_text.delta\ndata: " + `{"type":"response.output_text.delta","delta":"partial"}` + "\n\n" + creditSSE

	t.Run("compat_chat_stream_after_output_sanitizes_and_bypasses_rule", func(t *testing.T) {
		repo := &openAIStream403AccountRepo{}
		body := []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}],"stream":true}`)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		bindPassthroughRule(c, PlatformOpenAI, []string{"credit_balance_exhausted", "no credits remaining"}, http.StatusTooManyRequests)

		svc := &OpenAIGatewayService{
			cfg:              rawChatCompletionsTestConfig(),
			rateLimitService: &RateLimitService{accountRepo: repo},
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(createdAndCreditSSE)),
			}},
		}
		account := rawChatCompletionsTestAccount()
		account.Credentials["pool_mode"] = true
		_, err := svc.ForwardAsChatCompletions(context.Background(), c, account, body, "", "")
		require.Error(t, err)
		require.Equal(t, 1, repo.setErrorCalls)
		require.NotContains(t, rec.Body.String(), "credit_balance_exhausted")
		require.NotContains(t, rec.Body.String(), "no credits remaining")
		require.Contains(t, rec.Body.String(), openAIUpstreamAccessUnavailableClientMessage)
	})

	t.Run("compat_anthropic_stream_before_output_fails_over", func(t *testing.T) {
		repo := &openAIStream403AccountRepo{}
		body := []byte(`{"model":"gpt-5","max_tokens":32,"messages":[{"role":"user","content":"hi"}],"stream":true}`)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		bindPassthroughRule(c, PlatformOpenAI, []string{"credit_balance_exhausted", "no credits remaining"}, http.StatusTooManyRequests)

		svc := &OpenAIGatewayService{
			cfg:              rawChatCompletionsTestConfig(),
			rateLimitService: &RateLimitService{accountRepo: repo},
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(createdAndCreditSSE)),
			}},
		}
		account := rawChatCompletionsTestAccount()
		account.Credentials["pool_mode"] = true
		_, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, OpenAICreditBalanceExhaustedReason, failoverErr.Reason)
		require.False(t, failoverErr.RetryableOnSameAccount)
		require.False(t, c.Writer.Written())
		require.Equal(t, 1, repo.setErrorCalls)
	})

	t.Run("compat_anthropic_stream_after_output_sanitizes_and_bypasses_rule", func(t *testing.T) {
		repo := &openAIStream403AccountRepo{}
		body := []byte(`{"model":"gpt-5","max_tokens":32,"messages":[{"role":"user","content":"hi"}],"stream":true}`)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		bindPassthroughRule(c, PlatformOpenAI, []string{"credit_balance_exhausted", "no credits remaining"}, http.StatusTooManyRequests)

		svc := &OpenAIGatewayService{
			cfg:              rawChatCompletionsTestConfig(),
			rateLimitService: &RateLimitService{accountRepo: repo},
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(createdDeltaAndCreditSSE)),
			}},
		}
		account := rawChatCompletionsTestAccount()
		account.Credentials["pool_mode"] = true
		_, err := svc.ForwardAsAnthropic(context.Background(), c, account, body, "", "")
		require.Error(t, err)
		require.Equal(t, 1, repo.setErrorCalls)
		require.NotContains(t, rec.Body.String(), "credit_balance_exhausted")
		require.NotContains(t, rec.Body.String(), "no credits remaining")
		require.Contains(t, rec.Body.String(), openAIUpstreamAccessUnavailableClientMessage)
	})

	t.Run("raw_chat_stream_before_output_fails_over", func(t *testing.T) {
		repo := &openAIStream403AccountRepo{}
		body := []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}],"stream":true}`)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")

		svc := &OpenAIGatewayService{
			cfg:              rawChatCompletionsTestConfig(),
			rateLimitService: &RateLimitService{accountRepo: repo},
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader("data: " + testCreditExhaustedBody + "\n\n")),
			}},
		}
		account := rawChatCompletionsTestAccount()
		account.Credentials["pool_mode"] = true
		_, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, body, "")
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, GatewayFailureReason("credit_balance_exhausted"), failoverErr.Reason)
		require.False(t, failoverErr.RetryableOnSameAccount)
		require.False(t, c.Writer.Written())
		require.Equal(t, 1, repo.setErrorCalls)
	})

	t.Run("raw_chat_stream_after_output_sanitizes", func(t *testing.T) {
		repo := &openAIStream403AccountRepo{}
		body := []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}],"stream":true}`)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")

		stream := "data: {\"id\":\"chatcmpl-1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-5\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"}}]}\n\n" +
			"data: " + testCreditExhaustedBody + "\n\n"
		svc := &OpenAIGatewayService{
			cfg:              rawChatCompletionsTestConfig(),
			rateLimitService: &RateLimitService{accountRepo: repo},
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
				Body:       io.NopCloser(strings.NewReader(stream)),
			}},
		}
		account := rawChatCompletionsTestAccount()
		account.Credentials["pool_mode"] = true
		_, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, body, "")
		require.Error(t, err)
		require.Equal(t, 1, repo.setErrorCalls)
		require.NotContains(t, rec.Body.String(), "credit_balance_exhausted")
		require.NotContains(t, rec.Body.String(), "no credits remaining")
		require.Contains(t, rec.Body.String(), openAIUpstreamAccessUnavailableClientMessage)
	})

	t.Run("raw_chat_nonstreaming_200_error_body_fails_over", func(t *testing.T) {
		repo := &openAIStream403AccountRepo{}
		body := []byte(`{"model":"gpt-5","messages":[{"role":"user","content":"hi"}],"stream":false}`)
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")

		svc := &OpenAIGatewayService{
			cfg:              rawChatCompletionsTestConfig(),
			rateLimitService: &RateLimitService{accountRepo: repo},
			httpUpstream: &httpUpstreamRecorder{resp: &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(testCreditExhaustedBody)),
			}},
		}
		account := rawChatCompletionsTestAccount()
		account.Credentials["pool_mode"] = true
		_, err := svc.forwardAsRawChatCompletions(context.Background(), c, account, body, "")
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, GatewayFailureReason("credit_balance_exhausted"), failoverErr.Reason)
		require.False(t, c.Writer.Written())
		require.Equal(t, 1, repo.setErrorCalls)
	})
}

func TestOpenAIAPIKeyCreditBalanceExhausted_WebSocketIngressAndBridge(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const creditErrorFrame = `{"type":"error","error":{"code":"credit_balance_exhausted","type":"insufficient_quota","message":"You have no credits remaining."}}`
	const deltaFrame = `{"type":"response.output_text.delta","delta":"partial"}`

	t.Run("ws_http_bridge_before_output_fails_over", func(t *testing.T) {
		repo := &openAIStream403AccountRepo{}
		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader("event: error\ndata: " + creditErrorFrame + "\n\n")),
		}}
		svc := &OpenAIGatewayService{
			cfg:              &config.Config{},
			httpUpstream:     upstream,
			rateLimitService: &RateLimitService{accountRepo: repo},
		}
		account := &Account{ID: 55, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1, Credentials: map[string]any{"pool_mode": true}}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
		payload := []byte(`{"type":"response.create","model":"gpt-5","input":"hi"}`)
		var writes [][]byte

		_, err := svc.proxyOpenAIWSHTTPBridgeTurn(
			context.Background(), c, account, "sk-test", payload, len(payload),
			"gpt-5", "", "", "", "", 1, nil,
			func(message []byte) error {
				writes = append(writes, append([]byte(nil), message...))
				return nil
			},
		)
		var failoverErr *UpstreamFailoverError
		require.ErrorAs(t, err, &failoverErr)
		require.Equal(t, GatewayFailureReason("credit_balance_exhausted"), failoverErr.Reason)
		require.Empty(t, writes)
		require.Equal(t, 1, repo.setErrorCalls)
	})

	t.Run("ws_http_bridge_after_output_sanitizes", func(t *testing.T) {
		repo := &openAIStream403AccountRepo{}
		upstream := &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body:       io.NopCloser(strings.NewReader("data: " + deltaFrame + "\n\nevent: error\ndata: " + creditErrorFrame + "\n\n")),
		}}
		svc := &OpenAIGatewayService{
			cfg:              &config.Config{},
			httpUpstream:     upstream,
			rateLimitService: &RateLimitService{accountRepo: repo},
		}
		account := &Account{ID: 56, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1, Credentials: map[string]any{"pool_mode": true}}
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodGet, "/v1/responses", nil)
		payload := []byte(`{"type":"response.create","model":"gpt-5","input":"hi"}`)
		var writes []string

		_, err := svc.proxyOpenAIWSHTTPBridgeTurn(
			context.Background(), c, account, "sk-test", payload, len(payload),
			"gpt-5", "", "", "", "", 1, nil,
			func(message []byte) error {
				writes = append(writes, string(message))
				return nil
			},
		)
		require.Error(t, err)
		var failoverErr *UpstreamFailoverError
		require.NotErrorAs(t, err, &failoverErr)
		require.Equal(t, 1, repo.setErrorCalls)
		combined := strings.Join(writes, "\n")
		require.NotContains(t, combined, "credit_balance_exhausted")
		require.NotContains(t, combined, "no credits remaining")
		require.Contains(t, combined, openAIUpstreamAccessUnavailableClientMessage)
	})

	t.Run("ws_ingress_before_output_fails_over_and_after_output_sanitizes", func(t *testing.T) {
		for _, afterOutput := range []bool{false, true} {
			name := "before_output"
			events := [][]byte{[]byte(creditErrorFrame)}
			if afterOutput {
				name = "after_output"
				events = [][]byte{[]byte(deltaFrame), []byte(creditErrorFrame)}
			}
			t.Run(name, func(t *testing.T) {
				cfg := newOpenAIWSV2TestConfig()
				cfg.Security.URLAllowlist.Enabled = false
				cfg.Security.URLAllowlist.AllowInsecureHTTP = true
				cfg.Gateway.OpenAIWS.MaxConnsPerAccount = 1
				cfg.Gateway.OpenAIWS.MinIdlePerAccount = 0
				cfg.Gateway.OpenAIWS.MaxIdlePerAccount = 1
				cfg.Gateway.OpenAIWS.QueueLimitPerConn = 8
				cfg.Gateway.OpenAIWS.DialTimeoutSeconds = 3
				cfg.Gateway.OpenAIWS.ReadTimeoutSeconds = 3
				cfg.Gateway.OpenAIWS.WriteTimeoutSeconds = 3

				pool := newOpenAIWSConnPool(cfg)
				pool.setClientDialerForTest(&openAIWSCaptureDialer{conn: &openAIWSCaptureConn{events: events}})
				account := Account{
					ID: 5419, Name: "openai-ingress-credit", Platform: PlatformOpenAI,
					Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true, Concurrency: 1,
					Credentials: map[string]any{"api_key": "sk-test", "pool_mode": true},
					Extra:       map[string]any{"responses_websockets_v2_enabled": true},
				}
				repo := &openAIWSIngressCapacityShedRepo{stubOpenAIAccountRepo: stubOpenAIAccountRepo{accounts: []Account{account}}}
				svc := &OpenAIGatewayService{
					accountRepo: repo, rateLimitService: &RateLimitService{accountRepo: repo},
					httpUpstream: &httpUpstreamRecorder{}, cache: &stubGatewayCache{}, cfg: cfg,
					openaiWSResolver: NewOpenAIWSProtocolResolver(cfg), toolCorrector: NewCodexToolCorrector(),
					openaiWSPool: pool,
				}

				errCh := make(chan error, 1)
				wsServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					conn, err := coderws.Accept(w, r, &coderws.AcceptOptions{CompressionMode: coderws.CompressionContextTakeover})
					if err != nil {
						errCh <- err
						return
					}
					defer func() { _ = conn.CloseNow() }()
					rec := httptest.NewRecorder()
					ginCtx, _ := gin.CreateTestContext(rec)
					ginCtx.Request = r.Clone(r.Context())
					readCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
					_, firstMessage, readErr := conn.Read(readCtx)
					cancel()
					if readErr != nil {
						errCh <- readErr
						return
					}
					errCh <- svc.ProxyResponsesWebSocketFromClient(r.Context(), ginCtx, conn, &account, "sk-test", firstMessage, nil)
				}))
				defer wsServer.Close()

				dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
				clientConn, _, err := coderws.Dial(dialCtx, "ws"+strings.TrimPrefix(wsServer.URL, "http"), nil)
				cancelDial()
				require.NoError(t, err)
				defer func() { _ = clientConn.CloseNow() }()

				writeCtx, cancelWrite := context.WithTimeout(context.Background(), 3*time.Second)
				require.NoError(t, clientConn.Write(writeCtx, coderws.MessageText, []byte(`{"type":"response.create","model":"gpt-5.1","stream":false}`)))
				cancelWrite()

				var frames []string
				expectedFrames := 1
				if afterOutput {
					expectedFrames = 2
				}
				for len(frames) < expectedFrames {
					readCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
					_, msg, readErr := clientConn.Read(readCtx)
					cancel()
					if readErr != nil {
						break
					}
					frames = append(frames, string(msg))
				}
				_ = clientConn.CloseNow()

				proxyErr := <-errCh
				if !afterOutput {
					require.Empty(t, frames, "before-output credit failure must not relay frame to client")
					var failoverErr *UpstreamFailoverError
					require.ErrorAs(t, proxyErr, &failoverErr)
					require.Equal(t, GatewayFailureReason("credit_balance_exhausted"), failoverErr.Reason)
					require.False(t, failoverErr.RetryableOnSameAccount)
				} else {
					require.Len(t, frames, 2)
					combined := strings.Join(frames, "\n")
					require.NotContains(t, combined, "credit_balance_exhausted")
					require.NotContains(t, combined, "no credits remaining")
					require.Contains(t, combined, openAIUpstreamAccessUnavailableClientMessage)
					require.Equal(t, "upstream_error", gjson.Get(frames[len(frames)-1], "error.code").String())
				}
			})
		}
	})
}
