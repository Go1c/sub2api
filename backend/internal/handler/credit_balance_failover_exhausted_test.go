//go:build unit

package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/model"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type stubErrorPassthroughRepoForCreditTest struct {
	rules []*model.ErrorPassthroughRule
}

func (s *stubErrorPassthroughRepoForCreditTest) List(context.Context) ([]*model.ErrorPassthroughRule, error) {
	return s.rules, nil
}
func (s *stubErrorPassthroughRepoForCreditTest) GetByID(context.Context, int64) (*model.ErrorPassthroughRule, error) {
	return nil, nil
}
func (s *stubErrorPassthroughRepoForCreditTest) Create(context.Context, *model.ErrorPassthroughRule) (*model.ErrorPassthroughRule, error) {
	return nil, nil
}
func (s *stubErrorPassthroughRepoForCreditTest) Update(context.Context, *model.ErrorPassthroughRule) (*model.ErrorPassthroughRule, error) {
	return nil, nil
}
func (s *stubErrorPassthroughRepoForCreditTest) Delete(context.Context, int64) error {
	return nil
}

func newTestCreditPassthroughService(t *testing.T, platform string, codes []int, keywords []string) *service.ErrorPassthroughService {
	t.Helper()
	svc := service.NewErrorPassthroughService(&stubErrorPassthroughRepoForCreditTest{
		rules: []*model.ErrorPassthroughRule{{
			ID:              1,
			Name:            "broad-passthrough",
			Enabled:         true,
			Priority:        1,
			Platforms:       []string{platform},
			ErrorCodes:      codes,
			Keywords:        keywords,
			MatchMode:       model.MatchModeAny,
			PassthroughCode: true,
			PassthroughBody: true,
		}},
	}, nil)
	return svc
}

func TestOpenAIGatewayHandler_CreditExhaustedFailoverExhaustedNeverLeaks(t *testing.T) {
	gin.SetMode(gin.TestMode)

	ptSvc := newTestCreditPassthroughService(t, service.PlatformOpenAI, []int{http.StatusTooManyRequests, http.StatusBadRequest}, []string{"credit_balance_exhausted"})
	h := &OpenAIGatewayHandler{errorPassthroughService: ptSvc}

	t.Run("responses_failover_exhausted", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
		h.handleFailoverExhausted(c, &service.UpstreamFailoverError{
			StatusCode:       http.StatusTooManyRequests,
			Stage:            service.GatewayFailureStageAccountAuth,
			Reason:           service.GatewayFailureReason("credit_balance_exhausted"),
			ClientStatusCode: http.StatusBadGateway,
			ClientMessage:    "Upstream access is temporarily unavailable, please retry later",
			ResponseHeaders:  http.Header{"Retry-After": []string{"60"}},
			ResponseBody:     []byte(`{"error":{"code":"credit_balance_exhausted","message":"Add credits"}}`),
		}, false)

		require.Equal(t, http.StatusBadGateway, rec.Code)
		require.Empty(t, rec.Header().Get("Retry-After"))
		require.NotContains(t, rec.Body.String(), "credit_balance_exhausted")
		require.NotContains(t, rec.Body.String(), "Add credits")
		require.JSONEq(t, `{"error":{"type":"upstream_error","message":"Upstream access is temporarily unavailable, please retry later"}}`, rec.Body.String())
	})

	t.Run("anthropic_compat_failover_exhausted", func(t *testing.T) {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		h.handleAnthropicFailoverExhausted(c, &service.UpstreamFailoverError{
			StatusCode:       http.StatusTooManyRequests,
			Stage:            service.GatewayFailureStageAccountAuth,
			Reason:           service.GatewayFailureReason("credit_balance_exhausted"),
			ClientStatusCode: http.StatusBadGateway,
			ClientMessage:    "Upstream access is temporarily unavailable, please retry later",
			ResponseHeaders:  http.Header{"Retry-After": []string{"60"}},
			ResponseBody:     []byte(`{"error":{"code":"credit_balance_exhausted","message":"Add credits"}}`),
		}, false)

		require.Equal(t, http.StatusBadGateway, rec.Code)
		require.Empty(t, rec.Header().Get("Retry-After"))
		require.NotContains(t, rec.Body.String(), "credit_balance_exhausted")
		require.NotContains(t, rec.Body.String(), "Add credits")
	})
}

func TestGatewayHandler_AnthropicCreditExhaustedFailoverExhaustedNeverLeaks(t *testing.T) {
	gin.SetMode(gin.TestMode)

	ptSvc := newTestCreditPassthroughService(t, service.PlatformAnthropic, []int{http.StatusBadRequest}, []string{"credit balance"})
	h := &GatewayHandler{errorPassthroughService: ptSvc}

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
	h.handleFailoverExhausted(c, &service.UpstreamFailoverError{
		StatusCode:       http.StatusBadRequest,
		Stage:            service.GatewayFailureStageAccountAuth,
		Reason:           service.GatewayFailureReason("anthropic_credit_balance_exhausted"),
		ClientStatusCode: http.StatusBadGateway,
		ClientMessage:    "Upstream access is temporarily unavailable, please retry later",
		ResponseBody:     []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API."}}`),
	}, service.PlatformAnthropic, false)

	require.Equal(t, http.StatusBadGateway, rec.Code)
	require.NotContains(t, rec.Body.String(), "credit balance")
	require.Contains(t, rec.Body.String(), "Upstream access is temporarily unavailable, please retry later")
}
