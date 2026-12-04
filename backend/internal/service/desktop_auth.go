package service

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

var (
	ErrDesktopAuthInvalidRequest = infraerrors.BadRequest(
		"DESKTOP_AUTH_INVALID_REQUEST",
		"invalid desktop authorization request",
	)
	ErrDesktopAuthInvalidCode = infraerrors.BadRequest(
		"DESKTOP_AUTH_INVALID_CODE",
		"authorization code is invalid or expired",
	)
	ErrDesktopAuthVerifierMismatch = infraerrors.BadRequest(
		"DESKTOP_AUTH_VERIFIER_MISMATCH",
		"PKCE verification failed",
	)
	ErrDesktopAuthUnavailable = infraerrors.ServiceUnavailable(
		"DESKTOP_AUTH_UNAVAILABLE",
		"desktop authorization is temporarily unavailable",
	)
)

const (
	DesktopAuthCodeTTL         = 2 * time.Minute
	DesktopAuthCodePrefix      = "dac_"
	DesktopAuthCodeBytes       = 32
	DesktopAuthDefaultClient   = "bestcodex"
	DesktopAuthCallbackPath    = "/callback"
	desktopAuthMinStateLen     = 16
	desktopAuthMaxStateLen     = 128
	desktopAuthMinVerifierLen  = 43
	desktopAuthMaxVerifierLen  = 128
	desktopAuthChallengeDigest = sha256.Size
)

type DesktopAuthCodeData struct {
	UserID        int64  `json:"user_id"`
	Client        string `json:"client"`
	RedirectURI   string `json:"redirect_uri"`
	CodeChallenge string `json:"code_challenge"`
}

type DesktopAuthStore interface {
	Store(ctx context.Context, codeHash string, data DesktopAuthCodeData, ttl time.Duration) error
	Consume(ctx context.Context, codeHash string) (*DesktopAuthCodeData, error)
}

type DesktopAuthUserReader interface {
	GetByID(ctx context.Context, id int64) (*User, error)
}

type DesktopAuthApproveInput struct {
	UserID              int64
	Client              string
	RedirectURI         string
	State               string
	CodeChallenge       string
	CodeChallengeMethod string
}

type DesktopAuthApproveResult struct {
	Code        string
	RedirectURL string
	ExpiresIn   int
}

type DesktopAuthExchangeInput struct {
	Code         string
	CodeVerifier string
	RedirectURI  string
}

type DesktopAuthService struct {
	store DesktopAuthStore
	users DesktopAuthUserReader
}

func NewDesktopAuthService(
	store DesktopAuthStore,
	users DesktopAuthUserReader,
) *DesktopAuthService {
	return &DesktopAuthService{
		store: store,
		users: users,
	}
}

func (s *DesktopAuthService) Approve(
	ctx context.Context,
	input DesktopAuthApproveInput,
) (*DesktopAuthApproveResult, error) {
	if s == nil || s.store == nil || s.users == nil {
		return nil, ErrDesktopAuthUnavailable
	}

	client, ok := normalizeDesktopAuthClient(input.Client)
	if !ok {
		return nil, ErrDesktopAuthInvalidRequest
	}
	redirectURI, ok := normalizeDesktopAuthRedirectURI(input.RedirectURI)
	if !ok {
		return nil, ErrDesktopAuthInvalidRequest
	}
	state := strings.TrimSpace(input.State)
	if !validDesktopAuthState(state) {
		return nil, ErrDesktopAuthInvalidRequest
	}
	if strings.TrimSpace(input.CodeChallengeMethod) != "S256" {
		return nil, ErrDesktopAuthInvalidRequest
	}
	codeChallenge := strings.TrimSpace(input.CodeChallenge)
	if !validDesktopAuthChallenge(codeChallenge) {
		return nil, ErrDesktopAuthInvalidRequest
	}

	user, err := s.users.GetByID(ctx, input.UserID)
	if err != nil {
		if errors.Is(err, ErrUserNotFound) {
			return nil, ErrUserNotActive
		}
		return nil, ErrDesktopAuthUnavailable.WithCause(err)
	}
	if user == nil || user.ID != input.UserID || !user.IsActive() {
		return nil, ErrUserNotActive
	}

	rawCode, err := newDesktopAuthCode()
	if err != nil {
		return nil, ErrDesktopAuthUnavailable.WithCause(err)
	}

	data := DesktopAuthCodeData{
		UserID:        user.ID,
		Client:        client,
		RedirectURI:   redirectURI,
		CodeChallenge: codeChallenge,
	}
	if err := s.store.Store(ctx, hashDesktopAuthCode(rawCode), data, DesktopAuthCodeTTL); err != nil {
		return nil, ErrDesktopAuthUnavailable.WithCause(err)
	}

	redirectURL := fmt.Sprintf(
		"%s?code=%s&state=%s",
		redirectURI,
		url.QueryEscape(rawCode),
		url.QueryEscape(state),
	)
	return &DesktopAuthApproveResult{
		Code:        rawCode,
		RedirectURL: redirectURL,
		ExpiresIn:   int(DesktopAuthCodeTTL.Seconds()),
	}, nil
}

func (s *DesktopAuthService) Exchange(
	ctx context.Context,
	input DesktopAuthExchangeInput,
) (*User, error) {
	if s == nil || s.store == nil || s.users == nil {
		return nil, ErrDesktopAuthUnavailable
	}

	rawCode := strings.TrimSpace(input.Code)
	if !validDesktopAuthCode(rawCode) {
		return nil, ErrDesktopAuthInvalidCode
	}
	codeVerifier := strings.TrimSpace(input.CodeVerifier)
	if !validDesktopAuthVerifier(codeVerifier) {
		return nil, ErrDesktopAuthInvalidRequest
	}
	redirectURI, ok := normalizeDesktopAuthRedirectURI(input.RedirectURI)
	if !ok {
		return nil, ErrDesktopAuthInvalidRequest
	}

	data, err := s.store.Consume(ctx, hashDesktopAuthCode(rawCode))
	if err != nil {
		if errors.Is(err, ErrDesktopAuthInvalidCode) {
			return nil, ErrDesktopAuthInvalidCode
		}
		return nil, ErrDesktopAuthUnavailable.WithCause(err)
	}
	if data == nil || data.UserID <= 0 {
		return nil, ErrDesktopAuthInvalidCode
	}

	if subtle.ConstantTimeCompare([]byte(redirectURI), []byte(data.RedirectURI)) != 1 {
		return nil, ErrDesktopAuthInvalidCode
	}

	computed := computeDesktopAuthChallenge(codeVerifier)
	if subtle.ConstantTimeCompare([]byte(computed), []byte(data.CodeChallenge)) != 1 {
		return nil, ErrDesktopAuthVerifierMismatch
	}

	user, err := s.users.GetByID(ctx, data.UserID)
	if err != nil {
		if errors.Is(err, ErrUserNotFound) {
			return nil, ErrUserNotActive
		}
		return nil, ErrDesktopAuthUnavailable.WithCause(err)
	}
	if user == nil || user.ID != data.UserID || !user.IsActive() {
		return nil, ErrUserNotActive
	}

	return user, nil
}

func normalizeDesktopAuthClient(raw string) (string, bool) {
	client := strings.ToLower(strings.TrimSpace(raw))
	if client == "" {
		return DesktopAuthDefaultClient, true
	}
	switch client {
	case DesktopAuthDefaultClient:
		return client, true
	default:
		return "", false
	}
}

func normalizeDesktopAuthRedirectURI(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 256 {
		return "", false
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", false
	}
	if parsed.Scheme != "http" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", false
	}
	host := strings.ToLower(parsed.Hostname())
	if host != "127.0.0.1" && host != "localhost" {
		return "", false
	}
	portText := parsed.Port()
	if portText == "" {
		return "", false
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return "", false
	}
	if parsed.Path != DesktopAuthCallbackPath || parsed.RawPath != "" {
		return "", false
	}
	canonical := fmt.Sprintf("http://%s:%d%s", host, port, DesktopAuthCallbackPath)
	if canonical != trimmed {
		return "", false
	}
	return canonical, true
}

func validDesktopAuthState(state string) bool {
	if len(state) < desktopAuthMinStateLen || len(state) > desktopAuthMaxStateLen {
		return false
	}
	return isRFC7636Unreserved(state)
}

func validDesktopAuthVerifier(verifier string) bool {
	if len(verifier) < desktopAuthMinVerifierLen || len(verifier) > desktopAuthMaxVerifierLen {
		return false
	}
	return isRFC7636Unreserved(verifier)
}

func validDesktopAuthChallenge(challenge string) bool {
	if len(challenge) != 43 {
		return false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(challenge)
	return err == nil && len(decoded) == desktopAuthChallengeDigest
}

func computeDesktopAuthChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func isRFC7636Unreserved(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '-' && c != '.' && c != '_' && c != '~' {
			return false
		}
	}
	return true
}

func newDesktopAuthCode() (string, error) {
	random := make([]byte, DesktopAuthCodeBytes)
	if _, err := rand.Read(random); err != nil {
		return "", err
	}
	return DesktopAuthCodePrefix + base64.RawURLEncoding.EncodeToString(random), nil
}

func validDesktopAuthCode(rawCode string) bool {
	if !strings.HasPrefix(rawCode, DesktopAuthCodePrefix) {
		return false
	}
	encoded := strings.TrimPrefix(rawCode, DesktopAuthCodePrefix)
	decoded, err := base64.RawURLEncoding.DecodeString(encoded)
	return err == nil && len(decoded) == DesktopAuthCodeBytes
}

func hashDesktopAuthCode(rawCode string) string {
	sum := sha256.Sum256([]byte(rawCode))
	return hex.EncodeToString(sum[:])
}
