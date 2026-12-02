// Package auth handles dashboard login: server-side sessions, the OAuth
// state, and working out which repositories a user may see.
//
// The browser only ever holds a random session ID. Redis stores the session
// under a hash of that ID, and the user's GitHub token inside it is
// encrypted, so neither a Redis dump nor a stolen backup gives a usable
// login.
package auth

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

const (
	// SessionLifetime matches GitHub's expiring user tokens.
	SessionLifetime = 8 * time.Hour
	sessionPrefix   = "mm:session:"
)

// ErrNoSession means the session does not exist or has expired.
var ErrNoSession = errors.New("no session")

// Session is a logged-in user.
type Session struct {
	UserID       int64     `json:"user_id"`
	GitHubUserID int64     `json:"github_user_id"`
	Login        string    `json:"login"`
	AvatarURL    string    `json:"avatar_url"`
	CreatedAt    time.Time `json:"created_at"`
	ExpiresAt    time.Time `json:"expires_at"`
	// Token is the user's GitHub token. It is encrypted at rest.
	Token string `json:"-"`
	// Access is cached; AccessAt says when it was computed.
	Access   *Access   `json:"access,omitempty"`
	AccessAt time.Time `json:"access_at"`
}

type storedSession struct {
	Session
	TokenEnc string `json:"token_enc"`
}

// Sessions stores sessions in Redis.
type Sessions struct {
	redis goredis.UniversalClient
	aead  cipher.AEAD
	now   func() time.Time
}

// NewSessions returns a store. key must be 32 bytes.
func NewSessions(redis goredis.UniversalClient, key []byte) (*Sessions, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("session key: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	return &Sessions{redis: redis, aead: aead, now: time.Now}, nil
}

// redisKey stores sessions under a hash of their ID, so keys read from Redis
// cannot be used as cookies.
func redisKey(id string) string {
	sum := sha256.Sum256([]byte(id))
	return sessionPrefix + hex.EncodeToString(sum[:])
}

func newID() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// Create stores a new session and returns its ID.
func (s *Sessions) Create(ctx context.Context, sess *Session) (string, error) {
	id, err := newID()
	if err != nil {
		return "", err
	}
	now := s.now()
	sess.CreatedAt, sess.ExpiresAt = now, now.Add(SessionLifetime)

	return id, s.save(ctx, id, sess)
}

func (s *Sessions) save(ctx context.Context, id string, sess *Session) error {
	ttl := sess.ExpiresAt.Sub(s.now())
	if ttl <= 0 {
		return ErrNoSession
	}

	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return err
	}
	key := redisKey(id)
	// Binding the ciphertext to the key stops it being copied between
	// sessions.
	sealed := s.aead.Seal(nonce, nonce, []byte(sess.Token), []byte(key))

	raw, err := json.Marshal(storedSession{Session: *sess, TokenEnc: base64.StdEncoding.EncodeToString(sealed)})
	if err != nil {
		return err
	}

	return s.redis.Set(ctx, key, raw, ttl).Err()
}

// Get loads a session. A missing, expired or tampered session is ErrNoSession.
func (s *Sessions) Get(ctx context.Context, id string) (*Session, error) {
	if id == "" {
		return nil, ErrNoSession
	}
	key := redisKey(id)
	raw, err := s.redis.Get(ctx, key).Bytes()
	if errors.Is(err, goredis.Nil) {
		return nil, ErrNoSession
	}
	if err != nil {
		return nil, err
	}

	var stored storedSession
	if err := json.Unmarshal(raw, &stored); err != nil {
		return nil, ErrNoSession
	}
	if !s.now().Before(stored.ExpiresAt) {
		return nil, ErrNoSession
	}

	sealed, err := base64.StdEncoding.DecodeString(stored.TokenEnc)
	if err != nil || len(sealed) < s.aead.NonceSize() {
		return nil, ErrNoSession
	}
	nonce, ciphertext := sealed[:s.aead.NonceSize()], sealed[s.aead.NonceSize():]
	token, err := s.aead.Open(nil, nonce, ciphertext, []byte(key))
	if err != nil {
		return nil, ErrNoSession
	}

	sess := stored.Session
	sess.Token = string(token)
	return &sess, nil
}

// SaveAccess caches a session's computed access.
func (s *Sessions) SaveAccess(ctx context.Context, id string, sess *Session, access *Access) error {
	sess.Access, sess.AccessAt = access, s.now()
	return s.save(ctx, id, sess)
}

func (s *Sessions) Delete(ctx context.Context, id string) error {
	if id == "" {
		return nil
	}
	return s.redis.Del(ctx, redisKey(id)).Err()
}
