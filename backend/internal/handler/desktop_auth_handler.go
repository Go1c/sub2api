package handler

import (
	"context"
	"log/slog"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/server/middleware"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type desktopAuthService interface {
	Approve(ctx context.Context, input service.DesktopAuthApproveInput) (*service.DesktopAuthApproveResult, error)
	Exchange(ctx context.Context, input service.DesktopAuthExchangeInput) (*service.User, error)
}

type desktopAuthTokenIssuer interface {
	GenerateTokenPair(ctx context.Context, user *service.User, familyID string) (*service.TokenPair, error)
	GenerateToken(ctx context.Context, user *service.User) (string, error)
	RecordSuccessfulLogin(ctx context.Context, userID int64)
}

type desktopAuthBackendModeReader interface {
	IsBackendModeEnabled(ctx context.Context) bool
}

type DesktopAuthHandler struct {
	service    desktopAuthService
	tokens     desktopAuthTokenIssuer
	settingSvc desktopAuthBackendModeReader
}

type DesktopAuthApproveRequest struct {
	Client              string `json:"client"`
	RedirectURI         string `json:"redirect_uri" binding:"required"`
	State               string `json:"state" binding:"required"`
	CodeChallenge       string `json:"code_challenge" binding:"required"`
	CodeChallengeMethod string `json:"code_challenge_method" binding:"required"`
}

type DesktopAuthApproveResponse struct {
	Code        string `json:"code"`
	RedirectURL string `json:"redirect_url"`
	ExpiresIn   int    `json:"expires_in"`
}

type DesktopAuthExchangeRequest struct {
	Code         string `json:"code" binding:"required"`
	CodeVerifier string `json:"code_verifier" binding:"required"`
	RedirectURI  string `json:"redirect_uri" binding:"required"`
}

func NewDesktopAuthHandler(
	svc desktopAuthService,
	tokens desktopAuthTokenIssuer,
	settingSvc desktopAuthBackendModeReader,
) *DesktopAuthHandler {
	return &DesktopAuthHandler{
		service:    svc,
		tokens:     tokens,
		settingSvc: settingSvc,
	}
}

// Approve issues a single-use PKCE authorization code for a desktop client on behalf of the logged-in user.
// POST /api/v1/desktop/auth/approve
func (h *DesktopAuthHandler) Approve(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")

	subject, ok := middleware.GetAuthSubjectFromContext(c)
	if !ok {
		response.Unauthorized(c, "User not authenticated")
		return
	}

	var req DesktopAuthApproveRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	result, err := h.service.Approve(c.Request.Context(), service.DesktopAuthApproveInput{
		UserID:              subject.UserID,
		Client:              req.Client,
		RedirectURI:         req.RedirectURI,
		State:               req.State,
		CodeChallenge:       req.CodeChallenge,
		CodeChallengeMethod: req.CodeChallengeMethod,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	response.Success(c, DesktopAuthApproveResponse{
		Code:        result.Code,
		RedirectURL: result.RedirectURL,
		ExpiresIn:   result.ExpiresIn,
	})
}

// Exchange verifies a single-use desktop PKCE authorization code and returns a standard auth token pair.
// POST /api/v1/desktop/auth/exchange
func (h *DesktopAuthHandler) Exchange(c *gin.Context) {
	c.Header("Cache-Control", "no-store")

	var req DesktopAuthExchangeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		response.BadRequest(c, "Invalid request: "+err.Error())
		return
	}

	user, err := h.service.Exchange(c.Request.Context(), service.DesktopAuthExchangeInput{
		Code:         req.Code,
		CodeVerifier: req.CodeVerifier,
		RedirectURI:  req.RedirectURI,
	})
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}

	if err := ensureLoginUserActive(user); err != nil {
		response.ErrorFrom(c, err)
		return
	}
	if h.settingSvc != nil && h.settingSvc.IsBackendModeEnabled(c.Request.Context()) && !user.IsAdmin() {
		response.ErrorFrom(c, infraerrors.Forbidden("BACKEND_MODE_ADMIN_ONLY", "Backend mode is active. Only admin login is allowed."))
		return
	}
	if h.tokens == nil {
		response.ErrorFrom(c, service.ErrDesktopAuthUnavailable)
		return
	}

	h.tokens.RecordSuccessfulLogin(c.Request.Context(), user.ID)

	tokenPair, err := h.tokens.GenerateTokenPair(c.Request.Context(), user, "")
	if err != nil {
		slog.Error("failed to generate desktop auth token pair", "error", err, "user_id", user.ID)
		token, tokenErr := h.tokens.GenerateToken(c.Request.Context(), user)
		if tokenErr != nil {
			response.InternalError(c, "Failed to generate token")
			return
		}
		response.Success(c, AuthResponse{
			AccessToken: token,
			TokenType:   "Bearer",
			User:        dto.UserFromService(user),
		})
		return
	}

	response.Success(c, AuthResponse{
		AccessToken:  tokenPair.AccessToken,
		RefreshToken: tokenPair.RefreshToken,
		ExpiresIn:    tokenPair.ExpiresIn,
		TokenType:    "Bearer",
		User:         dto.UserFromService(user),
	})
}
