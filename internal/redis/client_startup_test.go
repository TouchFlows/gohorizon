package redis

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"syscall"
	"testing"
	"time"
)

// redisReply is a server error reply, as go-redis returns for LOADING, WRONGPASS and NOAUTH.
type redisReply string

func (e redisReply) Error() string { return string(e) }
func (redisReply) RedisError()     {}

func TestTransientStartupErrorRetriesLoadingAndNetworkOnly(t *testing.T) {
	refused := fmt.Errorf("connect to redis at 127.0.0.1:6379: %w", &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED})
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"loading", fmt.Errorf("connect: %w", redisReply("LOADING Redis is loading the dataset in memory")), true},
		{"refused", refused, true},
		{"wrong password", fmt.Errorf("connect: %w", redisReply("WRONGPASS invalid username-password pair")), false},
		{"no auth", redisReply("NOAUTH Authentication required."), false},
		{"tls", errors.New("tls: first record does not look like a TLS handshake"), false},
		{"unresolved name", fmt.Errorf("connect: %w", &net.DNSError{Err: "no such host", Name: "redis.invalid"}), true},
		{"bad address", fmt.Errorf("connect: %w", &net.AddrError{Err: "missing port in address", Addr: "no-port-here"}), false},
	}
	for _, c := range cases {
		if got := transientStartupError(c.err); got != c.want {
			t.Errorf("%s: transient = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestOpenWhenReadyWaitsForLoadingRedis(t *testing.T) {
	loading := fmt.Errorf("connect: %w", redisReply("LOADING Redis is loading the dataset in memory"))
	attempts, warned := 0, 0
	open := func(context.Context, Config, Keys) (*Client, error) {
		attempts++
		if attempts < 3 {
			return nil, loading
		}
		return &Client{}, nil
	}
	client, err := openWhenReady(context.Background(), Config{}, Keys{}, time.Second, time.Millisecond, func(error) { warned++ }, open)
	if err != nil || client == nil {
		t.Fatalf("expected a client after Redis finished loading, got %v, %v", client, err)
	}
	if attempts != 3 || warned != 1 {
		t.Fatalf("attempts = %d, warned = %d; want 3 and 1", attempts, warned)
	}
}

func TestOpenWhenReadyFailsAtOnceOnAuthError(t *testing.T) {
	attempts := 0
	auth := redisReply("WRONGPASS invalid username-password pair")
	open := func(context.Context, Config, Keys) (*Client, error) {
		attempts++
		return nil, auth
	}
	_, err := openWhenReady(context.Background(), Config{}, Keys{}, time.Minute, time.Millisecond, nil, open)
	if !errors.Is(err, auth) || attempts != 1 {
		t.Fatalf("err = %v, attempts = %d; want the auth error after one attempt", err, attempts)
	}
}

func TestOpenWhenReadyGivesUpAfterTheWait(t *testing.T) {
	loading := redisReply("LOADING Redis is loading the dataset in memory")
	attempts := 0
	open := func(context.Context, Config, Keys) (*Client, error) {
		attempts++
		return nil, loading
	}
	start := time.Now()
	_, err := openWhenReady(context.Background(), Config{}, Keys{}, 30*time.Millisecond, time.Millisecond, nil, open)
	if !errors.Is(err, loading) {
		t.Fatalf("err = %v, want the last LOADING error", err)
	}
	if attempts < 2 || time.Since(start) > 2*time.Second {
		t.Fatalf("attempts = %d after %v; want retries that stop near the wait", attempts, time.Since(start))
	}
}

func TestOpenWhenReadyStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	loading := redisReply("LOADING Redis is loading the dataset in memory")
	open := func(context.Context, Config, Keys) (*Client, error) {
		cancel()
		return nil, loading
	}
	start := time.Now()
	_, err := openWhenReady(ctx, Config{}, Keys{}, time.Minute, time.Hour, nil, open)
	if !errors.Is(err, context.Canceled) || time.Since(start) > 2*time.Second {
		t.Fatalf("err = %v after %v; want a prompt context.Canceled", err, time.Since(start))
	}
}

// loadingServer is a TCP listener that answers every command with a LOADING error, as a
// Redis that is still reading its dataset does.
func loadingServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				r := bufio.NewReader(c)
				for {
					line, err := r.ReadString('\n')
					if err != nil {
						return
					}
					if strings.HasPrefix(line, "*") {
						// Read and discard the array's bulk strings so the reply lines up.
						var n int
						fmt.Sscanf(line, "*%d", &n)
						for i := 0; i < n*2; i++ {
							if _, err := r.ReadString('\n'); err != nil {
								return
							}
						}
					}
					if _, err := c.Write([]byte("-LOADING Redis is loading the dataset in memory\r\n")); err != nil {
						return
					}
				}
			}(conn)
		}
	}()
	return ln.Addr().String()
}

func TestOpenAgainstALoadingServerIsRetriedUntilTheWaitEnds(t *testing.T) {
	addr := loadingServer(t)
	cfg := Config{Address: addr, DialTimeout: time.Second}
	start := time.Now()
	client, err := OpenWhenReady(context.Background(), cfg, Keys{}, 200*time.Millisecond, nil)
	if err == nil {
		client.Close()
		t.Fatal("expected an error while the server reports LOADING")
	}
	if !strings.Contains(err.Error(), "LOADING") {
		t.Fatalf("err = %v, want the server's LOADING reply", err)
	}
	if !transientStartupError(err) {
		t.Fatalf("a LOADING reply from a real connection must be transient: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 150*time.Millisecond {
		t.Fatalf("returned after %v; the wait was not honoured", elapsed)
	}
}
