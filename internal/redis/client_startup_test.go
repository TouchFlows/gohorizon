package redis

import (
	"context"
	"errors"
	"fmt"
	"net"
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
