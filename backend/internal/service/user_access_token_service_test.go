//go:build unit

package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type userAccessTokenRepoStub struct {
	mu         sync.Mutex
	byHash     map[string]*UserAccessToken
	byID       map[int64]*UserAccessToken
	nextID     int64
	touchCalls int
}

func newUserAccessTokenRepoStub() *userAccessTokenRepoStub {
	return &userAccessTokenRepoStub{
		byHash: make(map[string]*UserAccessToken),
		byID:   make(map[int64]*UserAccessToken),
		nextID: 1,
	}
}

func (r *userAccessTokenRepoStub) Create(_ context.Context, token *UserAccessToken) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if token == nil {
		return ErrUserAccessTokenNotFound
	}
	id := r.nextID
	r.nextID++
	now := time.Now().UTC()
	cp := *token
	cp.ID = id
	cp.CreatedAt = now
	cp.UpdatedAt = now
	r.byID[id] = &cp
	r.byHash[cp.TokenHash] = &cp
	token.ID = id
	token.CreatedAt = now
	token.UpdatedAt = now
	return nil
}

func (r *userAccessTokenRepoStub) GetByID(_ context.Context, id int64) (*UserAccessToken, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.byID[id]
	if !ok {
		return nil, ErrUserAccessTokenNotFound
	}
	cp := *t
	return &cp, nil
}

func (r *userAccessTokenRepoStub) GetByTokenHash(_ context.Context, hash string) (*UserAccessToken, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.byHash[hash]
	if !ok {
		return nil, ErrUserAccessTokenNotFound
	}
	cp := *t
	return &cp, nil
}

func (r *userAccessTokenRepoStub) ListByUserID(_ context.Context, userID int64) ([]UserAccessToken, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]UserAccessToken, 0)
	for _, t := range r.byID {
		if t.UserID == userID {
			out = append(out, *t)
		}
	}
	return out, nil
}

func (r *userAccessTokenRepoStub) RevokeByIDForUser(_ context.Context, userID, id int64, revokedAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.byID[id]
	if !ok || t.UserID != userID {
		return ErrUserAccessTokenNotFound
	}
	t.RevokedAt = &revokedAt
	t.UpdatedAt = revokedAt
	return nil
}

func (r *userAccessTokenRepoStub) TouchLastUsedAt(_ context.Context, id int64, usedAt, expiresAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.touchCalls++
	t, ok := r.byID[id]
	if !ok || t.RevokedAt != nil || !t.ExpiresAt.After(usedAt) {
		return nil
	}
	t.LastUsedAt = &usedAt
	t.ExpiresAt = expiresAt
	t.UpdatedAt = usedAt
	return nil
}

func TestUserAccessTokenService_Create_DefaultExpiresIn7Days(t *testing.T) {
	repo := newUserAccessTokenRepoStub()
	svc := NewUserAccessTokenService(repo)
	before := time.Now().UTC()

	created, err := svc.Create(context.Background(), 11, CreateUserAccessTokenInput{Name: "ci"})
	require.NoError(t, err)
	require.NotEmpty(t, created.Token)
	require.True(t, strings.HasPrefix(created.Token, userAccessTokenPrefix))
	require.Equal(t, "ci", created.Name)
	require.Equal(t, int64(11), created.UserID)
	require.Empty(t, created.TokenHash) // response model should not expose hash by accident in Token field path
	require.NotEmpty(t, created.TokenPrefix)
	require.True(t, strings.HasPrefix(created.TokenPrefix, userAccessTokenPrefix))

	// expires ≈ now + 7d
	wantMin := before.Add(7 * 24 * time.Hour).Add(-2 * time.Second)
	wantMax := before.Add(7 * 24 * time.Hour).Add(5 * time.Second)
	require.True(t, !created.ExpiresAt.Before(wantMin) && !created.ExpiresAt.After(wantMax),
		"expires_at=%v want ~7d", created.ExpiresAt)

	// stored hash matches plaintext
	sum := sha256.Sum256([]byte(created.Token))
	hash := hex.EncodeToString(sum[:])
	stored, err := repo.GetByTokenHash(context.Background(), hash)
	require.NoError(t, err)
	require.Equal(t, created.ID, stored.ID)
	require.Equal(t, hash, stored.TokenHash)
}

func TestUserAccessTokenService_Create_ExpiresInDaysValidation(t *testing.T) {
	repo := newUserAccessTokenRepoStub()
	svc := NewUserAccessTokenService(repo)

	for _, days := range []int{0, -1, 31, 100} {
		d := days
		_, err := svc.Create(context.Background(), 1, CreateUserAccessTokenInput{
			Name:          "x",
			ExpiresInDays: &d,
		})
		require.Error(t, err, "days=%d", days)
		require.ErrorIs(t, err, ErrUserAccessTokenInvalidExpires)
	}

	for _, days := range []int{1, 7, 30} {
		d := days
		created, err := svc.Create(context.Background(), 1, CreateUserAccessTokenInput{
			Name:          "ok",
			ExpiresInDays: &d,
		})
		require.NoError(t, err, "days=%d", days)
		require.NotEmpty(t, created.Token)
	}
}

func TestUserAccessTokenService_Create_NameRequired(t *testing.T) {
	svc := NewUserAccessTokenService(newUserAccessTokenRepoStub())
	_, err := svc.Create(context.Background(), 1, CreateUserAccessTokenInput{Name: "  "})
	require.ErrorIs(t, err, ErrUserAccessTokenInvalidName)
}

func TestUserAccessTokenService_List_DoesNotExposeTokenOrHash(t *testing.T) {
	repo := newUserAccessTokenRepoStub()
	svc := NewUserAccessTokenService(repo)

	created, err := svc.Create(context.Background(), 5, CreateUserAccessTokenInput{Name: "a"})
	require.NoError(t, err)

	list, err := svc.List(context.Background(), 5)
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Empty(t, list[0].Token)
	require.Empty(t, list[0].TokenHash)
	require.Equal(t, created.TokenPrefix, list[0].TokenPrefix)
	require.Equal(t, "a", list[0].Name)

	// other user cannot list
	other, err := svc.List(context.Background(), 99)
	require.NoError(t, err)
	require.Empty(t, other)
}

func TestUserAccessTokenService_Revoke_Ownership(t *testing.T) {
	repo := newUserAccessTokenRepoStub()
	svc := NewUserAccessTokenService(repo)

	created, err := svc.Create(context.Background(), 7, CreateUserAccessTokenInput{Name: "mine"})
	require.NoError(t, err)

	err = svc.Revoke(context.Background(), 99, created.ID)
	require.ErrorIs(t, err, ErrUserAccessTokenNotFound)

	err = svc.Revoke(context.Background(), 7, created.ID)
	require.NoError(t, err)

	stored, err := repo.GetByID(context.Background(), created.ID)
	require.NoError(t, err)
	require.NotNil(t, stored.RevokedAt)
}

func TestUserAccessTokenService_Validate_ActiveRevokedExpired(t *testing.T) {
	repo := newUserAccessTokenRepoStub()
	svc := NewUserAccessTokenService(repo)

	created, err := svc.Create(context.Background(), 3, CreateUserAccessTokenInput{Name: "v"})
	require.NoError(t, err)

	// active
	got, err := svc.ValidateToken(context.Background(), created.Token)
	require.NoError(t, err)
	require.Equal(t, int64(3), got.UserID)
	require.Equal(t, created.ID, got.ID)

	// revoked
	require.NoError(t, svc.Revoke(context.Background(), 3, created.ID))
	_, err = svc.ValidateToken(context.Background(), created.Token)
	require.ErrorIs(t, err, ErrUserAccessTokenRevoked)

	// expired
	days := 1
	expired, err := svc.Create(context.Background(), 3, CreateUserAccessTokenInput{Name: "e", ExpiresInDays: &days})
	require.NoError(t, err)
	// force expires_at in past via stub
	sum := sha256.Sum256([]byte(expired.Token))
	hash := hex.EncodeToString(sum[:])
	stored := repo.byHash[hash]
	past := time.Now().UTC().Add(-time.Hour)
	stored.ExpiresAt = past

	_, err = svc.ValidateToken(context.Background(), expired.Token)
	require.ErrorIs(t, err, ErrUserAccessTokenExpired)

	// invalid format
	_, err = svc.ValidateToken(context.Background(), "sk-not-uat")
	require.ErrorIs(t, err, ErrUserAccessTokenInvalid)
	_, err = svc.ValidateToken(context.Background(), "")
	require.ErrorIs(t, err, ErrUserAccessTokenInvalid)
}

func (r *userAccessTokenRepoStub) CountActiveByUserID(_ context.Context, userID int64, now time.Time) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, t := range r.byID {
		if t.UserID == userID && t.RevokedAt == nil && t.ExpiresAt.After(now) {
			n++
		}
	}
	return n, nil
}

func TestUserAccessTokenService_Create_ActiveCountLimit(t *testing.T) {
	repo := newUserAccessTokenRepoStub()
	svc := NewUserAccessTokenService(repo)

	for i := 0; i < userAccessTokenMaxActivePerUser; i++ {
		_, err := svc.Create(context.Background(), 21, CreateUserAccessTokenInput{Name: "t"})
		require.NoError(t, err, "create #%d", i+1)
	}

	_, err := svc.Create(context.Background(), 21, CreateUserAccessTokenInput{Name: "overflow"})
	require.ErrorIs(t, err, ErrUserAccessTokenLimitReached)

	// other user unaffected
	_, err = svc.Create(context.Background(), 22, CreateUserAccessTokenInput{Name: "other"})
	require.NoError(t, err)

	// after revoke, can create again
	list, err := svc.List(context.Background(), 21)
	require.NoError(t, err)
	require.NoError(t, svc.Revoke(context.Background(), 21, list[0].ID))
	_, err = svc.Create(context.Background(), 21, CreateUserAccessTokenInput{Name: "after-revoke"})
	require.NoError(t, err)
}

func TestUserAccessTokenService_Validate_UsesCacheAndRevokeClears(t *testing.T) {
	repo := newUserAccessTokenRepoStub()
	svc := NewUserAccessTokenService(repo)

	created, err := svc.Create(context.Background(), 3, CreateUserAccessTokenInput{Name: "cache"})
	require.NoError(t, err)

	// first hit loads from repo
	got, err := svc.ValidateToken(context.Background(), created.Token)
	require.NoError(t, err)
	require.Equal(t, created.ID, got.ID)

	// corrupt/remove from stub to prove cache hit
	sum := sha256.Sum256([]byte(created.Token))
	hash := hex.EncodeToString(sum[:])
	delete(repo.byHash, hash)

	got2, err := svc.ValidateToken(context.Background(), created.Token)
	require.NoError(t, err)
	require.Equal(t, created.ID, got2.ID)

	// restore for revoke path, then revoke should clear cache
	repo.byHash[hash] = repo.byID[created.ID]
	require.NoError(t, svc.Revoke(context.Background(), 3, created.ID))
	_, err = svc.ValidateToken(context.Background(), created.Token)
	require.ErrorIs(t, err, ErrUserAccessTokenRevoked)
}

func TestUserAccessTokenService_TouchLastUsed_Throttled(t *testing.T) {
	repo := newUserAccessTokenRepoStub()
	svc := NewUserAccessTokenService(repo)
	created, err := svc.Create(context.Background(), 1, CreateUserAccessTokenInput{Name: "t"})
	require.NoError(t, err)

	svc.TouchLastUsed(context.Background(), created.ID)
	first := repo.byID[created.ID].LastUsedAt
	require.NotNil(t, first)

	// second immediate touch should be throttled (LastUsedAt unchanged)
	time.Sleep(5 * time.Millisecond)
	svc.TouchLastUsed(context.Background(), created.ID)
	second := repo.byID[created.ID].LastUsedAt
	require.NotNil(t, second)
	require.True(t, first.Equal(*second), "expected touch throttle within 60s")
}

func TestUserAccessTokenService_TouchLastUsed_SlidesExpiresAtTo30Days(t *testing.T) {
	repo := newUserAccessTokenRepoStub()
	svc := NewUserAccessTokenService(repo)
	curNow := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	svc.now = func() time.Time { return curNow }

	days := 1
	created, err := svc.Create(context.Background(), 1, CreateUserAccessTokenInput{
		Name:          "short-lived",
		ExpiresInDays: &days,
	})
	require.NoError(t, err)
	require.Equal(t, curNow.Add(24*time.Hour), created.ExpiresAt)

	// Simulate near-expiry (only 10s left)
	nearExpiryNow := curNow.Add(24*time.Hour - 10*time.Second)
	curNow = nearExpiryNow

	svc.TouchLastUsed(context.Background(), created.ID)

	stored, err := repo.GetByID(context.Background(), created.ID)
	require.NoError(t, err)
	require.NotNil(t, stored.LastUsedAt)
	require.Equal(t, nearExpiryNow, *stored.LastUsedAt)
	require.Equal(t, nearExpiryNow.Add(30*24*time.Hour), stored.ExpiresAt)
}

func TestUserAccessTokenService_TouchLastUsed_EvictsValidateCacheForNearExpiryToken(t *testing.T) {
	repo := newUserAccessTokenRepoStub()
	svc := NewUserAccessTokenService(repo)
	t0 := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	curNow := t0
	svc.now = func() time.Time { return curNow }

	days := 1
	created, err := svc.Create(context.Background(), 5, CreateUserAccessTokenInput{
		Name:          "near-expiry-cached",
		ExpiresInDays: &days,
	})
	require.NoError(t, err)

	// Force token to expire in 10s from t0
	repo.byID[created.ID].ExpiresAt = t0.Add(10 * time.Second)

	// First ValidateToken populates positive cache (30s TTL) with old ExpiresAt = t0 + 10s
	got, err := svc.ValidateToken(context.Background(), created.Token)
	require.NoError(t, err)
	require.Equal(t, t0.Add(10*time.Second), got.ExpiresAt)

	// TouchLastUsed slides ExpiresAt to t0 + 30d and must evict stale cache entry
	svc.TouchLastUsed(context.Background(), created.ID)

	// Advance +15s: past old ExpiresAt (+10s), still inside original 30s validateCache TTL
	curNow = t0.Add(15 * time.Second)
	gotAfter, err := svc.ValidateToken(context.Background(), created.Token)
	require.NoError(t, err, "near-expiry token must not fail with TOKEN_EXPIRED from stale cache after TouchLastUsed")
	require.Equal(t, t0.Add(30*24*time.Hour), gotAfter.ExpiresAt)
}

func TestUserAccessTokenService_TouchLastUsed_ThrottleWindowAndSubsequentSlide(t *testing.T) {
	repo := newUserAccessTokenRepoStub()
	svc := NewUserAccessTokenService(repo)
	t0 := time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)
	curNow := t0
	svc.now = func() time.Time { return curNow }

	days := 1
	created, err := svc.Create(context.Background(), 8, CreateUserAccessTokenInput{
		Name:          "sliding-throttle",
		ExpiresInDays: &days,
	})
	require.NoError(t, err)

	// First touch at t0 + 10s
	t1 := t0.Add(10 * time.Second)
	curNow = t1
	svc.TouchLastUsed(context.Background(), created.ID)
	require.Equal(t, 1, repo.touchCalls)
	stored1, err := repo.GetByID(context.Background(), created.ID)
	require.NoError(t, err)
	require.Equal(t, t1, *stored1.LastUsedAt)
	require.Equal(t, t1.Add(30*24*time.Hour), stored1.ExpiresAt)

	// Second touch within 60s window (t1 + 45s) -> throttled, no repo call
	curNow = t1.Add(45 * time.Second)
	svc.TouchLastUsed(context.Background(), created.ID)
	require.Equal(t, 1, repo.touchCalls)
	stored2, err := repo.GetByID(context.Background(), created.ID)
	require.NoError(t, err)
	require.Equal(t, t1, *stored2.LastUsedAt)
	require.Equal(t, t1.Add(30*24*time.Hour), stored2.ExpiresAt)

	// Third touch after 60s window (t1 + 61s) -> writes and slides again
	t3 := t1.Add(61 * time.Second)
	curNow = t3
	svc.TouchLastUsed(context.Background(), created.ID)
	require.Equal(t, 2, repo.touchCalls)
	stored3, err := repo.GetByID(context.Background(), created.ID)
	require.NoError(t, err)
	require.Equal(t, t3, *stored3.LastUsedAt)
	require.Equal(t, t3.Add(30*24*time.Hour), stored3.ExpiresAt)
}

func TestUserAccessTokenService_TouchLastUsed_DoesNotResurrectRevokedOrExpired(t *testing.T) {
	repo := newUserAccessTokenRepoStub()
	svc := NewUserAccessTokenService(repo)
	t0 := time.Date(2026, 12, 9, 16, 0, 0, 0, time.UTC)
	curNow := t0
	svc.now = func() time.Time { return curNow }

	days := 1
	revokedTok, err := svc.Create(context.Background(), 9, CreateUserAccessTokenInput{
		Name:          "revoked-tok",
		ExpiresInDays: &days,
	})
	require.NoError(t, err)
	origRevokedExp := revokedTok.ExpiresAt

	expiredTok, err := svc.Create(context.Background(), 9, CreateUserAccessTokenInput{
		Name:          "expired-tok",
		ExpiresInDays: &days,
	})
	require.NoError(t, err)
	origExpiredExp := expiredTok.ExpiresAt

	// Revoke first token at t0 + 5s, then attempt TouchLastUsed
	curNow = t0.Add(5 * time.Second)
	require.NoError(t, svc.Revoke(context.Background(), 9, revokedTok.ID))
	curNow = t0.Add(70 * time.Second)
	svc.TouchLastUsed(context.Background(), revokedTok.ID)

	storedRevoked, err := repo.GetByID(context.Background(), revokedTok.ID)
	require.NoError(t, err)
	require.NotNil(t, storedRevoked.RevokedAt)
	require.Nil(t, storedRevoked.LastUsedAt)
	require.Equal(t, origRevokedExp, storedRevoked.ExpiresAt)
	_, err = svc.ValidateToken(context.Background(), revokedTok.Token)
	require.ErrorIs(t, err, ErrUserAccessTokenRevoked)

	// Advance past second token's expiry (t0 + 25h), then attempt TouchLastUsed
	curNow = t0.Add(25 * time.Hour)
	svc.TouchLastUsed(context.Background(), expiredTok.ID)

	storedExpired, err := repo.GetByID(context.Background(), expiredTok.ID)
	require.NoError(t, err)
	require.Nil(t, storedExpired.LastUsedAt)
	require.Equal(t, origExpiredExp, storedExpired.ExpiresAt)
	_, err = svc.ValidateToken(context.Background(), expiredTok.Token)
	require.ErrorIs(t, err, ErrUserAccessTokenExpired)
}
