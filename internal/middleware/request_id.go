
package middleware

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"

	"github.com/gin-gonic/gin"
)

const RequestIDKey = "request_id"

func RequestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		id := make([]byte, 16)

		if _, err := rand.Read(id); err != nil {
			c.AbortWithStatus(http.StatusInternalServerError)
			return
		}

		requestID := hex.EncodeToString(id)

		c.Set(RequestIDKey, requestID)
		c.Header("X-Request-ID", requestID)

		c.Next()
	}
}
