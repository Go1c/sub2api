//go:build unit

package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	servermiddleware "github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type desktopAuthServiceStub struct {
	approveResult *service.DesktopAuthApproveResult
	approveErr    error
	approveInput  service.DesktopAuthApproveInput
	approveCalls  int

	exchangeUser  *service.User
	exchangeErr   error
	exchangeInput service.DesktopAuthExchangeInput
	exchangeCalls int
}

func (s *desktopAuthServiceStub) Approve(
	_ context.Context,
	input service.DesktopAuthApproveInput,
) (*service.DesktopAuthApproveResult, error) {
	s.approveCalls++
	s.approveInput = input
	return s.approveResult, s.approveErr
}

func (s *desktopAuthServiceStub) Exchange(
	_ context.Context,
	input service.DesktopAuthExchangeInput,
) (*service.User, error) {
	s.exchangeCalls++
	s.exchangeInput = input
	return s.exchangeUser, s.exchangeErr
}

type desktopAuthTokenIssuerStub struct {
	pair             *service.TokenPair
	pairErr          error
	accessToken      string
	accessTokenErr   error
	recordedLoginIDs []int64
}

func (s *desktopAuthTokenIssuerStub) GenerateTokenPair(
	_ context.Context,
	_ *service.User,
	_ string,
) (*service.TokenPair, error) {
	return s.pair, s.pairErr
}

func (s *desktopAuthTokenIssuerStub) GenerateToken(
	_ context.Context,
	_ *service.User,
) (string, error) {
	return s.accessToken, s.accessTokenErr
}

func (s *desktopAuthTokenIssuerStub) RecordSuccessfulLogin(_ context.Context, userID int64) {
	s.recordedLoginIDs = append(s.recordedLoginIDs, userID)
}

type desktopAuthBackendModeStub struct {
	enabled bool
}

func (s desktopAuthBackendModeStub) IsBackendModeEnabled(_ context.Context) bool {
	return s.enabled
}

func TestDesktopAuthHandlerApproveReturnsCodeAndRedirectURL(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stub := &desktopAuthServiceStub{
		approveResult: &service.DesktopAuthApproveResult{
			Code:        "dac_testcode",
			RedirectURL: "http://127.0.0.1:54321/callback?code=dac_testcode&state=state-1234567890123456",
			ExpiresIn:   120,
		},
	}
	h := NewDesktopAuthHandler(stub, &desktopAuthTokenIssuerStub{}, desktopAuthBackendModeStub{})

	body := bytes.NewBufferString(`{
		"client":"bestcodex",
		"redirect_uri":"http://127.0.0.1:54321/callback",
		"state":"state-1234567890123456",
		"code_challenge":"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM",
		"code_challenge_method":"S256"
	}`)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/desktop/auth/approve", body)
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set(string(servermiddleware.ContextKeyUser), servermiddleware.AuthSubject{UserID: 42})

	h.Approve(c)

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
	require.Equal(t, "no-referrer", recorder.Header().Get("Referrer-Policy"))
	require.Equal(t, int64(42), stub.approveInput.UserID)
	require.Equal(t, "bestcodex", stub.approveInput.Client)

	var envelope response.Response
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &envelope))
	data, ok := envelope.Data.(map[string]any)
	require.True(t, ok)
	require.Equal(t, "dac_testcode", data["code"])
	require.Equal(t, float64(120), data["expires_in"])
	require.Equal(t, stub.approveResult.RedirectURL, data["redirect_url"])
}

func TestDesktopAuthHandlerApproveRequiresAuthentication(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stub := &desktopAuthServiceStub{}
	h := NewDesktopAuthHandler(stub, &desktopAuthTokenIssuerStub{}, desktopAuthBackendModeStub{})

	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/desktop/auth/approve", bytes.NewBufferString(`{}`))
	c.Request.Header.Set("Content-Type", "application/json")

	h.Approve(c)

	require.Equal(t, http.StatusUnauthorized, recorder.Code)
	require.Zero(t, stub.approveCalls)
}

func TestDesktopAuthHandlerExchangeReturnsStandardTokenPair(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stub := &desktopAuthServiceStub{
		exchangeUser: &service.User{
			ID:      42,
			Email:   "alice@example.com",
			Role:    service.RoleUser,
			Status:  service.StatusActive,
			Balance: 12.5,
		},
	}
	tokens := &desktopAuthTokenIssuerStub{
		pair: &service.TokenPair{
			AccessToken:  "access-jwt",
			RefreshToken: "refresh-jwt",
			ExpiresIn:    3600,
		},
	}
	h := NewDesktopAuthHandler(stub, tokens, desktopAuthBackendModeStub{})

	body := bytes.NewBufferString(`{
		"code":"dac_testcode",
		"code_verifier":"abcdefghijklmnopqrstuvwxyz0123456789_.-~ABCD",
		"redirect_uri":"http://127.0.0.1:54321/callback"
	}`)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/desktop/auth/exchange", body)
	c.Request.Header.Set("Content-Type", "application/json")

	h.Exchange(c)

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
	require.Equal(t, []int64{42}, tokens.recordedLoginIDs)

	var envelope response.Response
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &envelope))
	data, ok := envelope.Data.(map[string]any)
	require.True(t, ok)
	require.Equal(t, "access-jwt", data["access_token"])
	require.Equal(t, "refresh-jwt", data["refresh_token"])
	require.Equal(t, float64(3600), data["expires_in"])
	require.Equal(t, "Bearer", data["token_type"])
	userMap, ok := data["user"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, float64(42), userMap["id"])
	require.Equal(t, "alice@example.com", userMap["email"])
	require.Equal(t, float64(12.5), userMap["balance"])
}

func TestDesktopAuthHandlerExchangeBlocksNonAdminInBackendMode(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stub := &desktopAuthServiceStub{
		exchangeUser: &service.User{
			ID:     42,
			Email:  "alice@example.com",
			Role:   service.RoleUser,
			Status: service.StatusActive,
		},
	}
	tokens := &desktopAuthTokenIssuerStub{}
	h := NewDesktopAuthHandler(stub, tokens, desktopAuthBackendModeStub{enabled: true})

	body := bytes.NewBufferString(`{
		"code":"dac_testcode",
		"code_verifier":"abcdefghijklmnopqrstuvwxyz0123456789_.-~ABCD",
		"redirect_uri":"http://127.0.0.1:54321/callback"
	}`)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/desktop/auth/exchange", body)
	c.Request.Header.Set("Content-Type", "application/json")

	h.Exchange(c)

	require.Equal(t, http.StatusForbidden, recorder.Code)
	require.Empty(t, tokens.recordedLoginIDs)
}
