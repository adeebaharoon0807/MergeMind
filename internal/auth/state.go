package auth

import (
	"context"
	"errors"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

const (
	stateTTL    = 10 * time.Minute
	statePrefix = "mm:oauth-state:"
)

// States issues one-time OAuth state values, which stop another site from
// completing a login on a user's behalf.
type States struct {
	redis goredis.UniversalClient
}

func NewStates(redis goredis.UniversalClient) *States {
	return &States{redis: redis}
}

// Issue returns a new state value, valid for ten minutes.
func (s *States) Issue(ctx context.Context) (string, error) {
	state, err := newID()
	if err != nil {
		return "", err
	}
	if err := s.redis.SetNX(ctx, statePrefix+state, "1", stateTTL).Err(); err != nil {
		return "", err
	}
	return state, nil
}

// Consume reports whether state was issued and not yet used, and uses it up.
func (s *States) Consume(ctx context.Context, state string) (bool, error) {
	if state == "" {
		return false, nil
	}
	err := s.redis.GetDel(ctx, statePrefix+state).Err()
	if errors.Is(err, goredis.Nil) {
		return false, nil
	}
	return err == nil, err
}
