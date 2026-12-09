package middleware

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/adeebaharoon0807/MergeMind/internal/auth"
	"github.com/adeebaharoon0807/MergeMind/internal/handlers/dto"
	"github.com/gin-gonic/gin"
)

// SessionCookie holds the session ID.
const SessionCookie = "mm_session"

const (
	sessionKey   = "session"
	sessionIDKey = "session_id"
	accessKey    = "access"
)

func abort(c *gin.Context, status int, message string) {
	c.AbortWithStatusJSON(status, dto.ErrorResponse{Error: message})
}

// RequireSession lets a request through only with a valid session, and
// stores the session and the user's access in the context.
func RequireSession(sessions *auth.Sessions, resolver *auth.Resolver, log *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, _ := c.Cookie(SessionCookie)
		sess, err := sessions.Get(c.Request.Context(), id)
		if errors.Is(err, auth.ErrNoSession) {
			abort(c, http.StatusUnauthorized, "Not logged in")
			return
		}
		if err != nil {
			log.Error("could not load session", "request_id", c.GetString(RequestIDKey), "error", err)
			abort(c, http.StatusServiceUnavailable, "Service unavailable")
			return
		}

		access, err := resolver.Resolve(c.Request.Context(), id, sess)
		if errors.Is(err, auth.ErrTokenRevoked) {
			_ = sessions.Delete(c.Request.Context(), id)
			abort(c, http.StatusUnauthorized, "Your GitHub authorization ended; log in again")
			return
		}
		if errors.Is(err, auth.ErrAppAuthorizationRequired) {
			if deleteErr := sessions.Delete(c.Request.Context(), id); deleteErr != nil {
				log.Error("could not delete unauthorized GitHub session", "request_id", c.GetString(RequestIDKey), "error", deleteErr)
			}
			abort(c, http.StatusUnauthorized, "Your GitHub authorization is not linked to this app; log in again")
			return
		}
		if err != nil {
			log.Error("could not load access from GitHub", "request_id", c.GetString(RequestIDKey), "error", err)
			abort(c, http.StatusServiceUnavailable, "Could not reach GitHub")
			return
		}

		c.Set(sessionKey, sess)
		c.Set(sessionIDKey, id)
		c.Set(accessKey, access)
		c.Next()
	}
}

// Session returns the request's session. It is only set after
// RequireSession.
func Session(c *gin.Context) *auth.Session {
	s, _ := c.Get(sessionKey)
	sess, _ := s.(*auth.Session)
	return sess
}

func SessionID(c *gin.Context) string {
	return c.GetString(sessionIDKey)
}

// Access returns what the request's user can see.
func Access(c *gin.Context) *auth.Access {
	a, _ := c.Get(accessKey)
	access, _ := a.(*auth.Access)
	return access
}
