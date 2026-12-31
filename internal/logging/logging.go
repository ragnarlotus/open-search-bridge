// Package logging configures the application's structured diagnostic logs.
package logging

import (
	"errors"
	"io"
	"log/slog"
)

// New creates a text logger suitable for terminal output and systemd's journal.
func New(level string, output io.Writer) (*slog.Logger, error) {
	var minimum slog.Level
	switch level {
	case "DEBUG":
		minimum = slog.LevelDebug
	case "INFO":
		minimum = slog.LevelInfo
	case "WARN":
		minimum = slog.LevelWarn
	case "ERROR":
		minimum = slog.LevelError
	default:
		return nil, errors.New("unsupported logging level")
	}
	if output == nil {
		return nil, errors.New("logging output is required")
	}
	return slog.New(slog.NewTextHandler(output, &slog.HandlerOptions{Level: minimum})), nil
}
