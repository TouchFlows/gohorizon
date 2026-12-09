package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gohorizon/gohorizon/internal/config"
)

// TestTheServiceWritesAuditRecordsToTheSharedFile: with storage configured, an audit record reaches the
// shared file beside storage as well as the log.
func TestTheServiceWritesAuditRecordsToTheSharedFile(t *testing.T) {
	cfg := &config.Config{Storage: config.Storage{Path: filepath.Join(t.TempDir(), "gohorizon.db")}}
	var stderr bytes.Buffer
	logger, closeLog, err := serviceLog(cfg, &stderr)
	if err != nil {
		t.Fatalf("serviceLog: %v", err)
	}
	logger.Info("audit", "action", "worker-restart", "outcome", "allowed")
	closeLog()

	body, err := os.ReadFile(filepath.Join(filepath.Dir(cfg.Storage.Path), "audit.log"))
	if err != nil {
		t.Fatalf("the shared audit file was not written: %v", err)
	}
	if !strings.Contains(string(body), `"action":"worker-restart"`) || !strings.Contains(stderr.String(), `"action":"worker-restart"`) {
		t.Fatalf("the record should be in both the file and the log\nfile: %s\nlog: %s", body, stderr.String())
	}
}

// TestTheServiceRefusesToStartWhenItsAuditFileIsUnwritable: no action runs unrecorded.
func TestTheServiceRefusesToStartWhenItsAuditFileIsUnwritable(t *testing.T) {
	cfg := &config.Config{Storage: config.Storage{Path: filepath.Join(t.TempDir(), "gohorizon.db")}}
	if err := os.Mkdir(filepath.Join(filepath.Dir(cfg.Storage.Path), "audit.log"), 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	var stderr bytes.Buffer
	if _, _, err := serviceLog(cfg, &stderr); err == nil {
		t.Fatal("a service with an unwritable audit file was given a logger")
	}
}

// TestWithoutStorageTheServiceLogsWithoutAFile: no storage path means no shared file, and no refusal.
func TestWithoutStorageTheServiceLogsWithoutAFile(t *testing.T) {
	var stderr bytes.Buffer
	logger, closeLog, err := serviceLog(&config.Config{}, &stderr)
	if err != nil {
		t.Fatalf("serviceLog without storage: %v", err)
	}
	defer closeLog()
	logger.Info("supervisor started")
	if !strings.Contains(stderr.String(), "supervisor started") {
		t.Fatalf("the log lost a line:\n%s", stderr.String())
	}
}
