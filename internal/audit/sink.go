package audit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
)

// SinkFileName is the shared audit file, kept beside storage.path. The service and the host-side token
// commands both append to it, so a change made by either is in one place.
const SinkFileName = "audit.log"

// OpenSink opens the shared audit file beside storagePath for appending, owner-only. Each record is one
// JSON line written in a single call, so two processes appending to the file do not interleave a line.
func OpenSink(storagePath string) (*os.File, error) {
	if storagePath == "" {
		return nil, errors.New("the audit file is kept beside storage.path, which this configuration does not set")
	}
	dir := filepath.Dir(storagePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create audit directory %s: %w", dir, err)
	}
	path := filepath.Join(dir, SinkFileName)
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open audit file %s: %w", path, err)
	}
	return file, nil
}

// NewSinkLogger returns a logger that writes every record to primary, in the service log's format, and
// writes the audit records (those Record writes) to sink as well. The sink therefore holds the actions and
// nothing else. A nil sink makes it a plain logger.
func NewSinkLogger(primary io.Writer, sink io.Writer) *slog.Logger {
	options := &slog.HandlerOptions{Level: slog.LevelInfo}
	handler := sinkHandler{primary: slog.NewJSONHandler(primary, options)}
	if sink != nil {
		handler.sink = slog.NewJSONHandler(sink, options)
	}
	return slog.New(handler)
}

// sinkHandler sends every record to primary and copies the audit records to sink. The copy is best
// effort, as the primary write is: a lost audit line must not fail the action it describes.
type sinkHandler struct {
	primary slog.Handler
	sink    slog.Handler
}

func (h sinkHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.primary.Enabled(ctx, level)
}

func (h sinkHandler) Handle(ctx context.Context, record slog.Record) error {
	err := h.primary.Handle(ctx, record)
	if h.sink != nil && record.Message == recordMessage {
		if sinkErr := h.sink.Handle(ctx, record.Clone()); err == nil {
			err = sinkErr
		}
	}
	return err
}

func (h sinkHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := sinkHandler{primary: h.primary.WithAttrs(attrs)}
	if h.sink != nil {
		next.sink = h.sink.WithAttrs(attrs)
	}
	return next
}

func (h sinkHandler) WithGroup(name string) slog.Handler {
	next := sinkHandler{primary: h.primary.WithGroup(name)}
	if h.sink != nil {
		next.sink = h.sink.WithGroup(name)
	}
	return next
}
