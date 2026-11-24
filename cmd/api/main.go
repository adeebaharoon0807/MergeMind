
package main

import (
    "log"

    "github.com/gin-gonic/gin"
	"github.com/adeebaharoon0807/MergeMind/internal/middleware"
    "github.com/adeebaharoon0807/MergeMind/internal/handlers"
)

func main() {
    log.Println("Starting MergeMind API...")

   router := gin.New()

router.Use(middleware.RequestID())
router.Use(gin.Logger())
router.Use(gin.Recovery())

    handlers.RegisterRoutes(router)

    if err := router.Run(":9090"); err != nil {
        log.Fatal("Failed to start server:", err)
    }
}
