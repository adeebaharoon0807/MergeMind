package logging

import (
	"io"
	"log/slog"

	"github.com/adeebaharoon0807/MergeMind/internal/config"
)

// New returns a logger that writes text in development and JSON elsewhere.
func New(w io.Writer, cfg *config.Config, service string) *slog.Logger {
	opts := &slog.HandlerOptions{Level: cfg.LogLevel}

	var handler slog.Handler = slog.NewJSONHandler(w, opts)
	if cfg.IsDevelopment() {
		handler = slog.NewTextHandler(w, opts)
	}

	return slog.New(handler).With("service", service, "env", cfg.AppEnv)
}
