package middleware

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
)

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// RequireOrigin rejects requests that change data unless they come from the
// dashboard. With SameSite cookies this stops cross-site request forgery.
func RequireOrigin(origin string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !safeMethod(c.Request.Method) && c.GetHeader("Origin") != origin {
			abort(c, http.StatusForbidden, "Request must come from the dashboard")
			return
		}
		c.Next()
	}
}

// CORS lets the dashboard call the API from the browser with its session
// cookie. Other origins get no CORS headers, so browsers block them.
func CORS(origin string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Vary", "Origin")
		if c.GetHeader("Origin") != origin {
			c.Next()
			return
		}

		h := c.Writer.Header()
		h.Set("Access-Control-Allow-Origin", origin)
		h.Set("Access-Control-Allow-Credentials", "true")
		if c.Request.Method == http.MethodOptions && c.GetHeader("Access-Control-Request-Method") != "" {
			h.Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE")
			h.Set("Access-Control-Allow-Headers", "Content-Type")
			h.Set("Access-Control-Max-Age", strconv.Itoa(600))
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}
