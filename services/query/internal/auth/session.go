package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"
)

const (
	SessionPrefix     = "tws_"
	SessionTTL        = 7 * 24 * time.Hour
	LoginLimitPerMin  = 10
	loginWindowExpiry = 70 * time.Second
)

var (
	ErrUnknownSession = errors.New("unknown session")
	ErrRateLimited    = errors.New("rate limited")
)

// dummyPasswordHash is a valid cost-12 bcrypt hash compared when a login email does not exist,
// keeping response timing uniform between unknown emails and bad passwords.
var dummyPasswordHash = []byte("$2a$12$foK1N.6gae1SAK/VpUMbH.1vbxL1Wv6g2JMT5YMsq8Sg/JdBovZES")

// CheckPassword compares plaintext password against hash, running a dummy comparison if hash is empty.
func CheckPassword(passwordHash, password string) bool {
	if passwordHash == "" {
		_ = bcrypt.CompareHashAndPassword(dummyPasswordHash, []byte(password))
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(passwordHash), []byte(password)) == nil
}

// NewSessionToken generates "tws_" + base64url(32 random bytes).
func NewSessionToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return SessionPrefix + base64.RawURLEncoding.EncodeToString(b[:]), nil
}

const alnumLower = "abcdefghijklmnopqrstuvwxyz0123456789"

func randomLowerAlnum(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	out := make([]byte, n)
	for i, v := range b {
		out[i] = alnumLower[int(v)%len(alnumLower)]
	}
	return string(out), nil
}

// NewProjectID generates "proj_<8 random lowercase alnum>" per docs/contracts/http.md.
func NewProjectID() (string, error) {
	s, err := randomLowerAlnum(8)
	if err != nil {
		return "", err
	}
	return "proj_" + s, nil
}

// NewAPIKey generates a new plaintext API key ("tw_<28 random lowercase alnum>") and its 10-char prefix.
func NewAPIKey() (key, prefix, hash string, err error) {
	s, err := randomLowerAlnum(28)
	if err != nil {
		return "", "", "", err
	}
	key = "tw_" + s
	return key, key[:10], HashKey(key), nil
}

type sessionValue struct {
	UserID string `json:"userId"`
}

// Sessions stores dashboard login sessions and enforces per-email login rate limits.
type Sessions interface {
	CreateSession(ctx context.Context, userID string, ttl time.Duration) (token string, expiresAt time.Time, err error)
	UserID(ctx context.Context, token string) (string, error)
	DeleteSession(ctx context.Context, token string) error
	AllowLogin(ctx context.Context, lowerEmail string) error
}

// RedisSessions implements Sessions against Redis using the keys in docs/contracts/README.md.
type RedisSessions struct {
	Client *redis.Client
	Now    func() time.Time
}

func (r *RedisSessions) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func sessionRedisKey(token string) string {
	return "sess:" + HashKey(token)
}

func loginRateKey(lowerEmail string, t time.Time) string {
	return fmt.Sprintf("rl:login:%s:%d", lowerEmail, t.UTC().Unix()/60)
}

func (r *RedisSessions) CreateSession(ctx context.Context, userID string, ttl time.Duration) (string, time.Time, error) {
	tok, err := NewSessionToken()
	if err != nil {
		return "", time.Time{}, err
	}
	exp := r.now().UTC().Add(ttl)
	b, _ := json.Marshal(sessionValue{UserID: userID})
	if err := r.Client.Set(ctx, sessionRedisKey(tok), b, ttl).Err(); err != nil {
		return "", time.Time{}, err
	}
	return tok, exp, nil
}

func (r *RedisSessions) UserID(ctx context.Context, token string) (string, error) {
	raw, err := r.Client.Get(ctx, sessionRedisKey(token)).Bytes()
	if errors.Is(err, redis.Nil) {
		return "", ErrUnknownSession
	}
	if err != nil {
		return "", err
	}
	var sv sessionValue
	if err := json.Unmarshal(raw, &sv); err != nil || sv.UserID == "" {
		return "", ErrUnknownSession
	}
	return sv.UserID, nil
}

func (r *RedisSessions) DeleteSession(ctx context.Context, token string) error {
	return r.Client.Del(ctx, sessionRedisKey(token)).Err()
}

// AllowLogin increments rl:login:<lowercased email>:<unix minute> and fails with ErrRateLimited
// above 10 attempts per minute.
func (r *RedisSessions) AllowLogin(ctx context.Context, lowerEmail string) error {
	key := loginRateKey(lowerEmail, r.now())
	pipe := r.Client.Pipeline()
	incr := pipe.Incr(ctx, key)
	pipe.Expire(ctx, key, loginWindowExpiry)
	if _, err := pipe.Exec(ctx); err != nil {
		return err
	}
	if incr.Val() > LoginLimitPerMin {
		return ErrRateLimited
	}
	return nil
}
