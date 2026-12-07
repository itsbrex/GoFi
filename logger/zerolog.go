package logger

import (
	"fmt"
	"os"
	"strings"

	"github.com/d-fi/GoFi/internal/redact"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

func init() {
	// Read the DEBUG environment variable to determine the log level
	debugEnv := strings.ToLower(os.Getenv("DEBUG"))
	level := zerolog.InfoLevel

	if debugEnv == "true" {
		level = zerolog.DebugLevel
	}

	// Create a new logger with the desired level
	logger := zerolog.New(zerolog.ConsoleWriter{
		Out:        os.Stderr,
		TimeFormat: "2006-01-02 15:04:05",
		NoColor:    false,
	}).Level(level).With().Timestamp().Logger()

	// Assign the new logger to the package-level logger
	log.Logger = logger
}

// SetLogLevel sets the log level
func SetLogLevel(level zerolog.Level) {
	log.Logger = log.Logger.Level(level)
}

// write formats one line and cuts its links down to what is safe to show: a
// link can carry a session id or a signature. A level that is off formats
// nothing.
func write(event *zerolog.Event, msg string, args []any) {
	if event.Enabled() {
		event.Msg(redact.Text(fmt.Sprintf(msg, args...)))
	}
}

func Debug(msg string, args ...any) { write(log.Debug(), msg, args) }

func Info(msg string, args ...any) { write(log.Info(), msg, args) }

func Warn(msg string, args ...any) { write(log.Warn(), msg, args) }

func Error(msg string, args ...any) { write(log.Error(), msg, args) }

func Fatal(msg string, args ...any) { write(log.Fatal(), msg, args) }
