
package handlers

import (
    "net/http"

    "github.com/adeebaharoon0807/MergeMind/internal/handlers/dto"
    "github.com/gin-gonic/gin"
)

func respondError(c *gin.Context, status int, message string) {
    c.JSON(status, dto.ErrorResponse{
        Error: message,
    })
}

func respondSuccess(c *gin.Context, status int, data any) {
    c.JSON(status, data)
}

func respondInternalError(c *gin.Context) {
    respondError(
        c,
        http.StatusInternalServerError,
        "Internal server error",
    )
}
