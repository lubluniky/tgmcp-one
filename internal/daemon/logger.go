package daemon

import (
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/lubluniky/tgmcp-one/internal/config"
)

// NewLogger returns the logger of tgmcp processes: text lines written to w,
// at the level set by TGMCP_LOG_LEVEL (debug, info, warn, error; info if
// unset or unknown).
func NewLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: logLevel(os.Getenv(config.EnvLogLevel))}))
}

func logLevel(name string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
