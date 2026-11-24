
package handlers

import (
    "github.com/gin-gonic/gin"
    "github.com/adeebaharoon0807/MergeMind/internal/services"
)

func RegisterRoutes(router *gin.Engine) {
    userService := services.NewUserService()
    userHandler := NewUserHandler(userService)

    router.GET("/health", HealthCheck)

    api := router.Group("/api/v1")
    {
        api.POST("/users", userHandler.CreateUser)
        api.GET("/users", userHandler.GetUsers)
        api.GET("/users/:id", userHandler.GetUserByID)
        api.PUT("/users/:id", userHandler.UpdateUser)
        api.DELETE("/users/:id", userHandler.DeleteUser)
    }
}
