package repository

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/redis/go-redis/v9"
)

const desktopAuthCodeKeyPrefix = "desktop_auth_code:"

type desktopAuthStore struct {
	rdb *redis.Client
}

func NewDesktopAuthStore(rdb *redis.Client) service.DesktopAuthStore {
	return &desktopAuthStore{rdb: rdb}
}

func (s *desktopAuthStore) Store(
	ctx context.Context,
	codeHash string,
	data service.DesktopAuthCodeData,
	ttl time.Duration,
) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("marshal desktop auth code: %w", err)
	}
	return s.rdb.Set(ctx, desktopAuthCodeKeyPrefix+codeHash, raw, ttl).Err()
}

func (s *desktopAuthStore) Consume(
	ctx context.Context,
	codeHash string,
) (*service.DesktopAuthCodeData, error) {
	raw, err := s.rdb.GetDel(ctx, desktopAuthCodeKeyPrefix+codeHash).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, service.ErrDesktopAuthInvalidCode
	}
	if err != nil {
		return nil, err
	}

	var data service.DesktopAuthCodeData
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("unmarshal desktop auth code: %w", err)
	}
	return &data, nil
}
