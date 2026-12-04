package service

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type memoryDesktopAuthStore struct {
	items      map[string]DesktopAuthCodeData
	storeErr   error
	consumeErr error
	lastTTL    time.Duration
}

func newMemoryDesktopAuthStore() *memoryDesktopAuthStore {
	return &memoryDesktopAuthStore{items: make(map[string]DesktopAuthCodeData)}
}

func (s *memoryDesktopAuthStore) Store(
	_ context.Context,
	codeHash string,
	data DesktopAuthCodeData,
	ttl time.Duration,
) error {
	if s.storeErr != nil {
		return s.storeErr
	}
	s.lastTTL = ttl
	s.items[codeHash] = data
	return nil
}

func (s *memoryDesktopAuthStore) Consume(
	_ context.Context,
	codeHash string,
) (*DesktopAuthCodeData, error) {
	if s.consumeErr != nil {
		return nil, s.consumeErr
	}
	data, ok := s.items[codeHash]
	if !ok {
		return nil, ErrDesktopAuthInvalidCode
	}
	delete(s.items, codeHash)
	copied := data
	return &copied, nil
}

type desktopAuthUserStub struct {
	users map[int64]*User
	err   error
}

func (s *desktopAuthUserStub) GetByID(_ context.Context, id int64) (*User, error) {
	if s.err != nil {
		return nil, s.err
	}
	user, ok := s.users[id]
	if !ok {
		return nil, ErrUserNotFound
	}
	return user, nil
}

func testPKCEPair(verifier string) (string, string) {
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

func TestDesktopAuthService_ApproveAndExchangeSuccess(t *testing.T) {
	store := newMemoryDesktopAuthStore()
	users := &desktopAuthUserStub{
		users: map[int64]*User{
			42: {ID: 42, Email: "alice@example.com", Status: StatusActive},
		},
	}
	svc := NewDesktopAuthService(store, users)

	verifier, challenge := testPKCEPair("abcdefghijklmnopqrstuvwxyz0123456789_.-~ABCD")
	redirectURI := "http://127.0.0.1:54321/callback"
	state := "state-token-1234567890"

	approved, err := svc.Approve(context.Background(), DesktopAuthApproveInput{
		UserID:              42,
		Client:              "bestcodex",
		RedirectURI:         redirectURI,
		State:               state,
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
	})
	require.NoError(t, err)
	require.Equal(t, int(DesktopAuthCodeTTL.Seconds()), approved.ExpiresIn)
	require.Equal(t, DesktopAuthCodeTTL, store.lastTTL)
	require.True(t, validDesktopAuthCode(approved.Code))

	parsed, err := url.Parse(approved.RedirectURL)
	require.NoError(t, err)
	require.Equal(t, "http", parsed.Scheme)
	require.Equal(t, "127.0.0.1:54321", parsed.Host)
	require.Equal(t, "/callback", parsed.Path)
	require.Equal(t, approved.Code, parsed.Query().Get("code"))
	require.Equal(t, state, parsed.Query().Get("state"))

	user, err := svc.Exchange(context.Background(), DesktopAuthExchangeInput{
		Code:         approved.Code,
		CodeVerifier: verifier,
		RedirectURI:  redirectURI,
	})
	require.NoError(t, err)
	require.Equal(t, int64(42), user.ID)

	// Single-use: second exchange must fail.
	_, err = svc.Exchange(context.Background(), DesktopAuthExchangeInput{
		Code:         approved.Code,
		CodeVerifier: verifier,
		RedirectURI:  redirectURI,
	})
	require.ErrorIs(t, err, ErrDesktopAuthInvalidCode)
}

func TestDesktopAuthService_RejectsInvalidRequests(t *testing.T) {
	store := newMemoryDesktopAuthStore()
	users := &desktopAuthUserStub{
		users: map[int64]*User{
			42: {ID: 42, Email: "alice@example.com", Status: StatusActive},
		},
	}
	svc := NewDesktopAuthService(store, users)
	_, challenge := testPKCEPair("abcdefghijklmnopqrstuvwxyz0123456789_.-~ABCD")

	cases := []struct {
		name  string
		input DesktopAuthApproveInput
	}{
		{
			name: "non-loopback redirect",
			input: DesktopAuthApproveInput{
				UserID: 42, Client: "bestcodex",
				RedirectURI: "https://evil.example/callback", State: "state-token-1234567890",
				CodeChallenge: challenge, CodeChallengeMethod: "S256",
			},
		},
		{
			name: "missing port",
			input: DesktopAuthApproveInput{
				UserID: 42, Client: "bestcodex",
				RedirectURI: "http://127.0.0.1/callback", State: "state-token-1234567890",
				CodeChallenge: challenge, CodeChallengeMethod: "S256",
			},
		},
		{
			name: "wrong path",
			input: DesktopAuthApproveInput{
				UserID: 42, Client: "bestcodex",
				RedirectURI: "http://127.0.0.1:54321/other", State: "state-token-1234567890",
				CodeChallenge: challenge, CodeChallengeMethod: "S256",
			},
		},
		{
			name: "query in redirect_uri",
			input: DesktopAuthApproveInput{
				UserID: 42, Client: "bestcodex",
				RedirectURI: "http://127.0.0.1:54321/callback?foo=1", State: "state-token-1234567890",
				CodeChallenge: challenge, CodeChallengeMethod: "S256",
			},
		},
		{
			name: "plain method rejected",
			input: DesktopAuthApproveInput{
				UserID: 42, Client: "bestcodex",
				RedirectURI: "http://127.0.0.1:54321/callback", State: "state-token-1234567890",
				CodeChallenge: challenge, CodeChallengeMethod: "plain",
			},
		},
		{
			name: "short state rejected",
			input: DesktopAuthApproveInput{
				UserID: 42, Client: "bestcodex",
				RedirectURI: "http://127.0.0.1:54321/callback", State: "short",
				CodeChallenge: challenge, CodeChallengeMethod: "S256",
			},
		},
		{
			name: "unknown client rejected",
			input: DesktopAuthApproveInput{
				UserID: 42, Client: "unknown-app",
				RedirectURI: "http://127.0.0.1:54321/callback", State: "state-token-1234567890",
				CodeChallenge: challenge, CodeChallengeMethod: "S256",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.Approve(context.Background(), tc.input)
			require.ErrorIs(t, err, ErrDesktopAuthInvalidRequest)
		})
	}
}

func TestDesktopAuthService_ExchangeRejectsWrongVerifierAndBurnsCode(t *testing.T) {
	store := newMemoryDesktopAuthStore()
	users := &desktopAuthUserStub{
		users: map[int64]*User{
			42: {ID: 42, Email: "alice@example.com", Status: StatusActive},
		},
	}
	svc := NewDesktopAuthService(store, users)

	verifier, challenge := testPKCEPair("abcdefghijklmnopqrstuvwxyz0123456789_.-~ABCD")
	redirectURI := "http://127.0.0.1:54321/callback"
	approved, err := svc.Approve(context.Background(), DesktopAuthApproveInput{
		UserID:              42,
		RedirectURI:         redirectURI,
		State:               "state-token-1234567890",
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
	})
	require.NoError(t, err)

	_, err = svc.Exchange(context.Background(), DesktopAuthExchangeInput{
		Code:         approved.Code,
		CodeVerifier: "WRONG-verifier-0123456789_.-~ABCDEFGHIJKLMN",
		RedirectURI:  redirectURI,
	})
	require.ErrorIs(t, err, ErrDesktopAuthVerifierMismatch)

	// Even with the right verifier afterwards, the burned code cannot be reused.
	_, err = svc.Exchange(context.Background(), DesktopAuthExchangeInput{
		Code:         approved.Code,
		CodeVerifier: verifier,
		RedirectURI:  redirectURI,
	})
	require.ErrorIs(t, err, ErrDesktopAuthInvalidCode)
}

func TestDesktopAuthService_ExchangeRejectsMismatchedRedirectURIAndInactiveUser(t *testing.T) {
	store := newMemoryDesktopAuthStore()
	user := &User{ID: 42, Email: "alice@example.com", Status: StatusActive}
	users := &desktopAuthUserStub{users: map[int64]*User{42: user}}
	svc := NewDesktopAuthService(store, users)

	verifier, challenge := testPKCEPair("abcdefghijklmnopqrstuvwxyz0123456789_.-~ABCD")
	approved, err := svc.Approve(context.Background(), DesktopAuthApproveInput{
		UserID:              42,
		RedirectURI:         "http://127.0.0.1:54321/callback",
		State:               "state-token-1234567890",
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
	})
	require.NoError(t, err)

	_, err = svc.Exchange(context.Background(), DesktopAuthExchangeInput{
		Code:         approved.Code,
		CodeVerifier: verifier,
		RedirectURI:  "http://127.0.0.1:54322/callback",
	})
	require.ErrorIs(t, err, ErrDesktopAuthInvalidCode)

	// Re-approve, then disable user before exchange.
	approved2, err := svc.Approve(context.Background(), DesktopAuthApproveInput{
		UserID:              42,
		RedirectURI:         "http://localhost:54321/callback",
		State:               "state-token-1234567890",
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
	})
	require.NoError(t, err)
	user.Status = StatusDisabled

	_, err = svc.Exchange(context.Background(), DesktopAuthExchangeInput{
		Code:         approved2.Code,
		CodeVerifier: verifier,
		RedirectURI:  "http://localhost:54321/callback",
	})
	require.ErrorIs(t, err, ErrUserNotActive)
}

func TestDesktopAuthService_StoreFailureReturnsUnavailable(t *testing.T) {
	store := newMemoryDesktopAuthStore()
	store.storeErr = errors.New("redis down")
	users := &desktopAuthUserStub{
		users: map[int64]*User{
			42: {ID: 42, Email: "alice@example.com", Status: StatusActive},
		},
	}
	svc := NewDesktopAuthService(store, users)
	_, challenge := testPKCEPair("abcdefghijklmnopqrstuvwxyz0123456789_.-~ABCD")

	_, err := svc.Approve(context.Background(), DesktopAuthApproveInput{
		UserID:              42,
		RedirectURI:         "http://127.0.0.1:54321/callback",
		State:               "state-token-1234567890",
		CodeChallenge:       challenge,
		CodeChallengeMethod: "S256",
	})
	require.ErrorIs(t, err, ErrDesktopAuthUnavailable)
}
