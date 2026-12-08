//go:build harness

package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"github.com/gohorizon/gohorizon/internal/redis"
)

// TestDeadLetterListingOverHTTP parks a bad payload on the dead-letter stream of the real service and reads it
// back through the listing route. The service reads its DSN from a 0600 file, the way a deployment's secret
// does, so the config names the file and never the DSN. It needs the same DSN exports as the conformance
// harness and skips without them.
//
//	go test -tags harness ./tests/harness/ -run TestDeadLetterListingOverHTTP -v
func TestDeadLetterListingOverHTTP(t *testing.T) {
	ownerDSN := os.Getenv("GOHORIZON_HARNESS_OWNER_DSN")
	appDSN := os.Getenv("GOHORIZON_HARNESS_APP_DSN")
	if ownerDSN == "" || appDSN == "" {
		t.Skip("set GOHORIZON_HARNESS_OWNER_DSN and GOHORIZON_HARNESS_APP_DSN to run the harness against the local MariaDB")
	}
	fixture := fixtureApp(t)
	php := phpBinary(t)
	redisAddr := envOr("GOHORIZON_HARNESS_REDIS", "127.0.0.1:6379")
	redisDB, err := strconv.Atoi(envOr("GOHORIZON_HARNESS_REDIS_DB", "15"))
	if err != nil {
		t.Fatalf("GOHORIZON_HARNESS_REDIS_DB must be a number: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	owner := openDB(t, ownerDSN)
	createTable(t, ctx, owner)
	t.Cleanup(func() { dropTable(owner) })

	rdb := goredis.NewClient(&goredis.Options{Addr: redisAddr, DB: redisDB})
	t.Cleanup(func() { _ = rdb.Close() })
	keys, err := redis.NewKeys(Application, Environment)
	if err != nil {
		t.Fatalf("NewKeys: %v", err)
	}
	cleanRedis(t, ctx, rdb)
	t.Cleanup(func() { cleanRedis(t, context.Background(), rdb) })

	dir := t.TempDir()
	dsnFile := filepath.Join(dir, "tenant-admo.dsn")
	if err := os.WriteFile(dsnFile, []byte(appDSN), 0o600); err != nil {
		t.Fatalf("write the DSN file: %v", err)
	}
	listen := freeAddr(t)
	config := writeConfig(t, dir, configInput{
		listen: listen, redisAddr: redisAddr, redisDB: redisDB, fixture: fixture, php: php, dsnFile: dsnFile,
	})
	service := startService(t, buildBinary(t), config, listen, redisAddr, redisDB)
	t.Cleanup(func() { stopService(t, service) })

	base := "http://" + listen
	cookies := signInHarness(t, base)
	waitForHealth(t, base, cookies)

	// The marker sits in the payload. The listing must never show it, since a payload is customer data.
	const marker = "customer-text-7f3"
	bad := With(Envelope("job-dead-listed", "k-dead-listed", SinkRefused("feed", "r-dead-listed", marker)),
		map[string]any{"limits": map[string]any{"timeout_seconds": 0, "max_attempts": 2}})
	publish(t, ctx, rdb, keys, bad)
	waitFor(t, 60*time.Second, "the bad payload to be dead-lettered", func() bool {
		return readCounts(t, base, cookies).DeadLettered.Total == 1
	})

	request, err := http.NewRequest(http.MethodGet, base+"/api/v1/native/"+Application+"/"+Pipeline+"/dead?limit=50", nil)
	if err != nil {
		t.Fatalf("build the listing request: %v", err)
	}
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("list dead entries: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the listing: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("listing status = %d, want 200: %s", resp.StatusCode, body)
	}
	if bytes.Contains(body, []byte(marker)) || bytes.Contains(body, []byte(`"payload"`)) {
		t.Fatalf("listing exposes the payload: %s", body)
	}

	var page struct {
		Application string `json:"application"`
		Pipeline    string `json:"pipeline"`
		DeadJobs    []struct {
			ID       string `json:"id"`
			Attempts int    `json:"attempts"`
			Category string `json:"category"`
			DeadAt   string `json:"dead_at"`
		} `json:"dead_jobs"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode the listing: %v: %s", err, body)
	}
	if page.Application != Application || page.Pipeline != Pipeline {
		t.Fatalf("listing names %s/%s, want %s/%s", page.Application, page.Pipeline, Application, Pipeline)
	}
	if len(page.DeadJobs) != 1 {
		t.Fatalf("dead entries = %d, want 1: %s", len(page.DeadJobs), body)
	}
	entry := page.DeadJobs[0]
	if entry.Category != "handler" {
		t.Fatalf("category = %q, want handler: a sink that rejects a payload is a handler failure", entry.Category)
	}
	if entry.Attempts < 1 {
		t.Fatalf("attempts = %d, want at least 1", entry.Attempts)
	}
	if strings.TrimSpace(entry.DeadAt) == "" || strings.HasPrefix(entry.DeadAt, "0001-") {
		t.Fatalf("dead_at = %q, want the time the entry was dead-lettered", entry.DeadAt)
	}
}

// signInHarness signs in as the harness viewer and returns the session cookies. The service answers the
// health report and the listing only to a session, so every read in the harness carries these. It retries
// until the listener is up, since the sign-in is the first request that can prove it is.
func signInHarness(t *testing.T, base string) []*http.Cookie {
	t.Helper()
	var cookies []*http.Cookie
	waitFor(t, 60*time.Second, "the service to accept the harness sign-in", func() bool {
		body, err := json.Marshal(map[string]string{"name": HarnessOperator, "password": harnessPassword})
		if err != nil {
			return false
		}
		resp, err := http.Post(base+"/api/v1/session", "application/json", bytes.NewReader(body))
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return false
		}
		cookies = resp.Cookies()
		return true
	})
	return cookies
}

// getWithCookies reads one URL with the given session cookies.
func getWithCookies(url string, cookies []*http.Cookie) (*http.Response, error) {
	request, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	return http.DefaultClient.Do(request)
}
