package middleware

import (
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	goredis "github.com/redis/go-redis/v9"
)

// Limit allows Requests per Window for each key.
type Limit struct {
	Name     string
	Requests int64
	Window   time.Duration
	// Key identifies who is limited, such as the client IP or the user.
	Key func(c *gin.Context) string
}

// ByIP limits each client address. The router's trusted proxies decide what
// the client address is, so it cannot be spoofed.
func ByIP(c *gin.Context) string { return "ip:" + c.ClientIP() }

// ByUser limits each logged-in user. Use it after RequireSession.
func ByUser(c *gin.Context) string {
	if s := Session(c); s != nil {
		return fmt.Sprintf("user:%d", s.UserID)
	}
	return ByIP(c)
}

// RateLimit counts requests in fixed windows in Redis, so the limit holds
// across API instances. If Redis fails, requests are let through: the API
// stays up, and AI spending is still capped by the tenant budget.
func RateLimit(redis goredis.UniversalClient, limit Limit, log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		now := time.Now()
		window := now.Truncate(limit.Window)
		key := fmt.Sprintf("mm:rl:%s:%s:%d", limit.Name, limit.Key(c), window.Unix())

		ctx := c.Request.Context()
		count, err := redis.Incr(ctx, key).Result()
		if err == nil && count == 1 {
			err = redis.Expire(ctx, key, limit.Window+time.Second).Err()
		}
		if err != nil {
			log.Warn("rate limit unavailable", "limit", limit.Name, "error", err)
			c.Next()
			return
		}

		if count > limit.Requests {
			retry := window.Add(limit.Window).Sub(now)
			c.Header("Retry-After", strconv.Itoa(int(retry.Seconds())+1))
			abort(c, http.StatusTooManyRequests, "Too many requests")
			return
		}
		c.Next()
	}
}
