package provider

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/go-sql-driver/mysql"
)

// tableRE is what may be quoted into the statement. The table is configuration, not a value that
// can be parameterised, so it is checked against a bare identifier instead (config.Validate
// applies the same shape).
var tableRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// MySQLSink writes records into the application's own table (docs/adr/0015 item 1). The table
// belongs to the application's migrations; this sink only inserts, and its statement is a no-op
// when the row already exists, which is where the idempotency promise is kept (item 2).
type MySQLSink struct {
	db    *sql.DB
	table string
	query string
}

// OpenMySQL connects to the application's database with the DSN read from the environment. It
// pings before returning, so a database that is unreachable refuses startup instead of failing
// the first job, and it applies the timeouts the DSN does not set.
func OpenMySQL(ctx context.Context, dsn, table string) (*MySQLSink, error) {
	if !tableRE.MatchString(table) {
		return nil, fmt.Errorf("table %q must be a bare table name (letters, digits, underscore)", table)
	}
	if dsn == "" {
		return nil, errors.New("the application DSN is empty; applications[].database names a dsn_env that is unset or a dsn_file that is empty")
	}

	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, fmt.Errorf("the application DSN is not a MySQL DSN: %w", err)
	}
	// Timestamps are compared as time.Time by the handler's callers; the driver has to keep
	// them typed. The timeouts are bounds on a failure, not a tuning.
	cfg.ParseTime = true
	if cfg.Timeout == 0 {
		cfg.Timeout = 3 * time.Second
	}
	if cfg.ReadTimeout == 0 {
		cfg.ReadTimeout = 5 * time.Second
	}
	if cfg.WriteTimeout == 0 {
		cfg.WriteTimeout = 5 * time.Second
	}

	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		return nil, fmt.Errorf("open the application database: %w", err)
	}
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("connect to the application database: %w", err)
	}

	statement, err := insertStatement(table)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &MySQLSink{db: db, table: table, query: statement}, nil
}

// insertStatement is the one statement the sink runs. It is built separately from the
// connection so the idempotent upsert can be proved without a database: the no-op on a
// duplicate is what makes a redelivery leave the row the first delivery wrote
// (docs/adr/0015 item 2).
func insertStatement(table string) (string, error) {
	if !tableRE.MatchString(table) {
		return "", fmt.Errorf("table %q must be a bare table name (letters, digits, underscore)", table)
	}
	return "INSERT INTO `" + table + "` (idempotency_key, source, record_id, payload, observed_at)" +
		" VALUES (?, ?, ?, ?, ?)" +
		" ON DUPLICATE KEY UPDATE idempotency_key = idempotency_key", nil
}

// Store writes one record. The no-op on a duplicate is the whole idempotency story: the
// application's table has a unique key on idempotency_key, so a redelivery after a crash leaves
// the row it already wrote exactly as it is.
func (s *MySQLSink) Store(ctx context.Context, record Record) error {
	if _, err := s.db.ExecContext(ctx, s.query,
		record.IdempotencyKey, record.Source, record.RecordID, string(record.Data), record.ObservedAt,
	); err != nil {
		return fmt.Errorf("store %s/%s in %s: %w", record.Source, record.RecordID, s.table, err)
	}
	return nil
}

// Close releases the connection pool.
func (s *MySQLSink) Close() error { return s.db.Close() }
