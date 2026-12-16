//go:build unit

package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestAnthropicCreditBalance400_NeverPassesThroughEvenInPoolMode(t *testing.T) {
	gin.SetMode(gin.TestMode)

	const anthropicCreditBody = `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API. Please go to Plans & Billing to upgrade or purchase credits."}}`

	for _, poolMode := range []bool{false, true} {
		name := "ordinary_account"
		if poolMode {
			name = "pool_mode_account"
		}
		t.Run(name, func(t *testing.T) {
			repo := &openAIAuthPolicyAccountRepo{}
			rateLimits := NewRateLimitService(repo, nil, &config.Config{}, nil, nil)
			svc := &GatewayService{
				cfg:              &config.Config{},
				rateLimitService: rateLimits,
			}
			account := &Account{
				ID:       77,
				Name:     "anthropic-upstream",
				Platform: PlatformAnthropic,
				Type:     AccountTypeAPIKey,
				Credentials: map[string]any{
					"api_key":   "sk-ant-test",
					"pool_mode": poolMode,
				},
			}
			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)

			resp := &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(anthropicCreditBody)),
			}

			_, err := svc.handleErrorResponse(context.Background(), resp, c, account, "claude-sonnet-4-5")
			var failoverErr *UpstreamFailoverError
			require.ErrorAs(t, err, &failoverErr, "Anthropic 400 credit balance must trigger failover instead of passing through 400")
			require.Equal(t, GatewayFailureReason("anthropic_credit_balance_exhausted"), failoverErr.Reason)
			require.Equal(t, http.StatusBadGateway, failoverErr.ClientStatusCode)
			require.Equal(t, openAIUpstreamAccessUnavailableClientMessage, failoverErr.ClientMessage)
			require.False(t, c.Writer.Written(), "must not write raw 400 credit balance body to downstream")
			require.NotContains(t, rec.Body.String(), "credit balance")
			if poolMode {
				require.Zero(t, repo.setErrorCalls, "Anthropic pool_mode account stays active while failing over")
			} else {
				require.Equal(t, 1, repo.setErrorCalls, "ordinary Anthropic account is marked error")
			}
		})
	}
}
