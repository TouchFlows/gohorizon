// Command gohorizon runs the GoHorizon control plane.
//
//	gohorizon validate -config /etc/gohorizon/gohorizon.yaml
//	gohorizon run      -config /etc/gohorizon/gohorizon.yaml
//	gohorizon version
package main

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"strings"
	"syscall"
	"time"

	"github.com/gohorizon/gohorizon/internal/api"
	"github.com/gohorizon/gohorizon/internal/audit"
	"github.com/gohorizon/gohorizon/internal/auth"
	"github.com/gohorizon/gohorizon/internal/config"
	"github.com/gohorizon/gohorizon/internal/jobs/provider"
	"github.com/gohorizon/gohorizon/internal/jobs/talkwalker"
	"github.com/gohorizon/gohorizon/internal/supervisor"
	"github.com/gohorizon/gohorizon/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}

	command := args[0]
	if command == "token" {
		return runToken(args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "/etc/gohorizon/gohorizon.yaml", "path to gohorizon.yaml")
	password := fs.String("password", "", "for passwd: the password to hash (omit to read a line from standard input)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}

	switch command {
	case "version":
		fmt.Fprintln(stdout, version.Version)
		return 0
	case "validate":
		cfg, err := config.Load(*configPath)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if err := cfg.Validate(); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintf(stdout, "configuration OK: %s (%s)\n", *configPath, cfg.Application().ID)
		return 0
	case "passwd":
		secret := *password
		if secret == "" {
			line, err := bufio.NewReader(os.Stdin).ReadString('\n')
			if err != nil && !errors.Is(err, io.EOF) {
				fmt.Fprintln(stderr, err)
				return 1
			}
			secret = strings.TrimRight(line, "\r\n")
		}
		hash, err := auth.HashPassword(secret)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintln(stdout, hash)
		return 0
	case "run":
		return runService(*configPath, stdout, stderr)
	default:
		usage(stderr)
		return 2
	}
}

func runService(path string, stdout, stderr io.Writer) int {
	log := slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	cfg, err := config.Load(path)
	if err != nil {
		log.Error("configuration error", "error", err)
		return 1
	}
	if err := cfg.Validate(); err != nil {
		log.Error("configuration invalid", "error", err)
		return 1
	}
	serviceLogger, closeLog, err := serviceLog(cfg, stderr)
	if err != nil {
		log.Error("audit file is not usable", "error", err)
		return 1
	}
	defer closeLog()
	log = serviceLogger

	store, err := newAuthStore(cfg)
	if err != nil {
		// Authentication is a security control: a configured deployment that cannot
		// authenticate refuses to start rather than serving the API open.
		log.Error("authentication is not usable", "error", err)
		return 1
	}
	defer func() { _ = store.Close() }()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// The native job handlers this build implements. A configured pipeline with no handler here
	// refuses startup inside the service, so an empty map is the honest default when nothing is
	// configured (docs/adr/0015 item 6).
	// Each native application gets its own handlers, because a tenant's handlers write into that
	// tenant's database and must not reach another application's pipelines.
	var options []supervisor.Option
	var closers []func() error
	closeSinks := func() error {
		var errs []error
		for _, closer := range closers {
			errs = append(errs, closer())
		}
		return errors.Join(errs...)
	}
	defer func() {
		if err := closeSinks(); err != nil {
			log.Warn("could not close the job database connections", "error", err)
		}
	}()
	for _, app := range cfg.NativeApplications() {
		providerHandlers, closeProvider, err := provider.NewHandlers(ctx, *app)
		if err != nil {
			log.Error("the native job runtime is not usable", "application", app.ID, "error", err)
			return 1
		}
		closers = append(closers, closeProvider)
		talkwalkerHandlers, closeTalkwalker, err := talkwalker.NewHandlers(ctx, *app)
		if err != nil {
			log.Error("the native job runtime is not usable", "application", app.ID, "error", err)
			return 1
		}
		closers = append(closers, closeTalkwalker)
		for name, handler := range talkwalkerHandlers {
			providerHandlers[name] = handler
		}
		options = append(options, supervisor.WithApplicationHandlers(app.ID, providerHandlers))
	}

	service, err := supervisor.New(ctx, cfg, log, options...)
	if err != nil {
		log.Error("could not start", "error", err)
		return 1
	}
	defer service.Close()

	handler := api.NewRouter(service, log)
	if store != nil {
		handler = api.NewRouter(service, log, api.WithAuth(store))
	}
	server := &http.Server{
		Addr:              cfg.Server.Listen,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
	}
	serverErr := make(chan error, 1)
	go func() {
		log.Info("http server listening", "address", cfg.Server.Listen)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
		}
	}()

	runErr := make(chan error, 1)
	go func() { runErr <- service.Run(ctx) }()

	select {
	case err := <-serverErr:
		log.Error("http server failed", "error", err)
		stop()
		return 1
	case err := <-runErr:
		if err != nil {
			log.Error("supervisor stopped with an error", "error", err)
			return 1
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Warn("http server shutdown", "error", err)
	}
	log.Info("stopped")
	return 0
}

// newAuthStore builds the session store when the configuration has users. The signing key
// is read from the named environment variable, never from the file, and a key shorter
// than auth.MinKeyBytes is refused because a forgeable session is worse than none.
func newAuthStore(cfg *config.Config) (*auth.Store, error) {
	if !cfg.Server.Auth.Enabled() {
		return nil, nil
	}
	key := os.Getenv(cfg.Server.Auth.SessionKeyEnv)
	if key == "" {
		return nil, fmt.Errorf("server.auth.session_key_env: %s is unset or empty", cfg.Server.Auth.SessionKeyEnv)
	}
	users := make(map[string]auth.User, len(cfg.Server.Auth.Users))
	for _, user := range cfg.Server.Auth.Users {
		users[user.Name] = auth.User{PasswordHash: user.PasswordHash, Role: user.Role}
	}
	proxies, err := cfg.Server.ProxyPrefixes()
	if err != nil {
		return nil, err
	}
	tokens, err := openMachineTokens(cfg)
	if err != nil {
		return nil, err
	}
	return auth.New(auth.Options{
		Users:  users,
		Key:    []byte(key),
		TTL:    time.Duration(cfg.Server.Auth.SessionHours) * time.Hour,
		Tokens: tokens,
		// The limiter counts the client a trusted proxy forwarded for; without these the
		// whole deployment shares one count, because every request arrives from the proxy.
		TrustedProxies: proxies,
	})
}

// openMachineTokens opens the token store beside the storage database, bound to this install's
// identifier. Without a storage path there is no identifier to bind to, so no token is accepted.
func openMachineTokens(cfg *config.Config) (*auth.MachineTokens, error) {
	if cfg.Storage.Path == "" {
		return nil, nil
	}
	instanceID, err := supervisor.LoadInstanceID(cfg.Storage.Path)
	if err != nil {
		return nil, fmt.Errorf("instance identifier: %w", err)
	}
	return auth.OpenMachineTokens(cfg.Storage.Path, instanceID)
}

// runToken manages machine tokens from the host: create, rotate, revoke and list. It opens the same
// token database the service reads, so a change takes effect at the next request, with no restart.
func runToken(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return 2
	}
	action := args[0]
	fs := flag.NewFlagSet("token "+action, flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", "/etc/gohorizon/gohorizon.yaml", "path to gohorizon.yaml")
	name := fs.String("name", "", "create: a name for the token, so the audit trail reads as more than an id")
	permission := fs.String("permission", auth.PermissionRead, "create: read, or operator (which implies read)")
	id := fs.String("id", "", "rotate or revoke: the token's id, as list prints it")
	overlap := fs.Duration("overlap", auth.DefaultRotationOverlap, "rotate or rekey: how long the old token or key keeps working, 0 to 168h")
	assertionKey := fs.String("assertion-key", "", "create or rekey: a PEM public key (openssl pkey -pubout) that verifies the user assertions this token presents")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if cfg.Storage.Path == "" {
		fmt.Fprintln(stderr, "machine tokens are kept beside storage.path, which this configuration does not set")
		return 1
	}
	tokens, err := openMachineTokens(cfg)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	defer func() { _ = tokens.Close() }()

	ctx := context.Background()
	actor := operatorName()
	// A change is refused unless it can be recorded in the shared audit file first, so no token changes
	// without a line. list changes nothing and needs no file.
	var sink io.Writer
	if action != "list" {
		file, err := audit.OpenSink(cfg.Storage.Path)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		defer func() { _ = file.Close() }()
		sink = file
	}
	auditor := audit.New(audit.NewSinkLogger(stderr, sink))
	switch action {
	case "create":
		var key ed25519.PublicKey
		if *assertionKey != "" {
			var err error
			if key, err = readAssertionKey(*assertionKey); err != nil {
				fmt.Fprintln(stderr, err)
				return 1
			}
		}
		record, secret, err := tokens.CreateWithKey(ctx, *name, *permission, actor, key)
		if err != nil {
			auditTokenChange(auditor, audit.ActionTokenCreate, actor, audit.OutcomeRefused, err.Error())
			fmt.Fprintln(stderr, err)
			return 1
		}
		auditTokenChange(auditor, audit.ActionTokenCreate, actor, audit.OutcomeAllowed,
			fmt.Sprintf("token %s (%s), permission %s, delegation %s", record.Name, record.ID, record.Permission, delegationOf(record)))
		printSecret(stdout, record, secret)
		return 0
	case "rotate":
		record, secret, err := tokens.Rotate(ctx, *id, *overlap, actor)
		if err != nil {
			auditTokenChange(auditor, audit.ActionTokenRotate, actor, audit.OutcomeRefused, err.Error())
			fmt.Fprintln(stderr, err)
			return 1
		}
		auditTokenChange(auditor, audit.ActionTokenRotate, actor, audit.OutcomeAllowed,
			fmt.Sprintf("token %s replaced by %s (%s), overlap %s", record.RotatedFrom, record.Name, record.ID, *overlap))
		printSecret(stdout, record, secret)
		if *overlap == 0 {
			fmt.Fprintf(stdout, "the previous token %s is revoked now\n", record.RotatedFrom)
		} else {
			fmt.Fprintf(stdout, "the previous token %s keeps working for %s\n", record.RotatedFrom, *overlap)
		}
		return 0
	case "rekey":
		key, err := readAssertionKey(*assertionKey)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		record, err := tokens.Rekey(ctx, *id, key, *overlap)
		if err != nil {
			auditTokenChange(auditor, audit.ActionTokenRekey, actor, audit.OutcomeRefused, err.Error())
			fmt.Fprintln(stderr, err)
			return 1
		}
		auditTokenChange(auditor, audit.ActionTokenRekey, actor, audit.OutcomeAllowed,
			fmt.Sprintf("token %s (%s), overlap %s", record.Name, record.ID, *overlap))
		fmt.Fprintf(stdout, "rekeyed %s (%s)\n", record.ID, record.Name)
		if *overlap == 0 {
			fmt.Fprintln(stdout, "the previous assertion key is retired now")
		} else {
			fmt.Fprintf(stdout, "the previous assertion key keeps verifying for %s\n", *overlap)
		}
		return 0
	case "revoke":
		if err := tokens.Revoke(ctx, *id); err != nil {
			auditTokenChange(auditor, audit.ActionTokenRevoke, actor, audit.OutcomeRefused, err.Error())
			fmt.Fprintln(stderr, err)
			return 1
		}
		auditTokenChange(auditor, audit.ActionTokenRevoke, actor, audit.OutcomeAllowed, "token "+*id)
		fmt.Fprintf(stdout, "revoked %s\n", *id)
		return 0
	case "list":
		listed, err := tokens.List(ctx)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintln(stdout, "id\tname\tpermission\tcreated_by\tcreated_at\trotated_from\texpires_at\trevoked_at\tdelegation")
		for _, record := range listed {
			fmt.Fprintf(stdout, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", record.ID, record.Name, record.Permission,
				record.CreatedBy, record.CreatedAt.Format(time.RFC3339), record.RotatedFrom,
				timeOrDash(record.ExpiresAt), timeOrDash(record.RevokedAt), delegationOf(record))
		}
		return 0
	default:
		fmt.Fprintln(stderr, "usage: gohorizon token <create|rotate|rekey|revoke|list> [-config path] [flags]")
		return 2
	}
}

// printSecret shows a new token's secret exactly once; the store keeps only its hash.
func printSecret(w io.Writer, record auth.TokenRecord, secret string) {
	fmt.Fprintf(w, "id: %s\nname: %s\npermission: %s\nsecret: %s\n", record.ID, record.Name, record.Permission, secret)
	fmt.Fprintln(w, "the secret is shown once and cannot be read back; store it now")
}

// readAssertionKey reads the PEM public key a token's delegated assertions are verified with.
func readAssertionKey(path string) (ed25519.PublicKey, error) {
	pemBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return auth.ParseAssertionKey(pemBytes)
}

// auditTokenChange writes one host-side token change to the service log's format. The actor is the
// account that ran the command; no request was made, so the address is "local". The secret is never passed in.
func auditTokenChange(auditor *audit.Logger, action, actor, outcome, detail string) {
	auditor.Record(nil, audit.Event{Action: action, Outcome: outcome, User: actor, Address: "local", Detail: detail})
}

// serviceLog is the logger the service runs with. Audit records go to the shared file beside storage as well
// as the log. A service that cannot write that file refuses to start, so no action runs unrecorded. Without a
// storage path there is no file, and the audit records go to the log alone.
func serviceLog(cfg *config.Config, stderr io.Writer) (*slog.Logger, func(), error) {
	if cfg.Storage.Path == "" {
		return slog.New(slog.NewJSONHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo})), func() {}, nil
	}
	sink, err := audit.OpenSink(cfg.Storage.Path)
	if err != nil {
		return nil, nil, err
	}
	return audit.NewSinkLogger(stderr, sink), func() { _ = sink.Close() }, nil
}

// delegationOf says whether a token can make delegated requests, so an operator can tell a token that
// needs a key registered from one that is ready.
func delegationOf(record auth.TokenRecord) string {
	if len(record.AssertionKey) == 0 {
		return "none"
	}
	return "key"
}

func timeOrDash(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.Format(time.RFC3339)
}

// operatorName is the human who ran the command, recorded as the token's creator. The account the
// command runs under is the only identity a host-side command has.
func operatorName() string {
	if current, err := user.Current(); err == nil && current.Username != "" {
		return current.Username
	}
	if name := os.Getenv("USER"); name != "" {
		return name
	}
	return "unknown"
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: gohorizon <run|validate|passwd|version> [-config path]")
	fmt.Fprintln(w, "       gohorizon token <create|rotate|rekey|revoke|list> [-config path] [-name n -permission read|operator] [-assertion-key key.pem] [-id id] [-overlap 24h]")
	fmt.Fprintln(w, "       gohorizon passwd [-password value]   (hash a dashboard password; reads stdin when -password is omitted)")
}
