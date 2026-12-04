package repository

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestDesktopAuthStore_StoreAndConsumeOnce(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	store := NewDesktopAuthStore(rdb)
	want := service.DesktopAuthCodeData{
		UserID:        99,
		Client:        "bestcodex",
		RedirectURI:   "http://127.0.0.1:54321/callback",
		CodeChallenge: "challenge-hash",
	}

	require.NoError(t, store.Store(context.Background(), "hash-1", want, 2*time.Minute))

	got, err := store.Consume(context.Background(), "hash-1")
	require.NoError(t, err)
	require.Equal(t, &want, got)

	_, err = store.Consume(context.Background(), "hash-1")
	require.ErrorIs(t, err, service.ErrDesktopAuthInvalidCode)
}

func TestDesktopAuthStore_ExpiresByTTL(t *testing.T) {
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	store := NewDesktopAuthStore(rdb)
	require.NoError(t, store.Store(context.Background(), "hash-ttl", service.DesktopAuthCodeData{
		UserID: 7,
	}, 2*time.Minute))

	mr.FastForward(3 * time.Minute)

	_, err := store.Consume(context.Background(), "hash-ttl")
	require.ErrorIs(t, err, service.ErrDesktopAuthInvalidCode)
}
