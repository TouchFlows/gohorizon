package talkwalker

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/gohorizon/gohorizon/internal/config"
	"github.com/gohorizon/gohorizon/pkg/jobs"
)

// tableRE is what may be quoted into a statement: the table is configuration, not a value.
var tableRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// MySQLSink upserts into one indicator table of the tenant database.
type MySQLSink struct {
	db    *sql.DB
	table string
	query string
}

// OpenMySQL connects with the DSN the application's database names, and pings before it returns, so an
// unreachable database refuses startup rather than failing the first result.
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
	query, err := upsertStatement(table)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &MySQLSink{db: db, table: table, query: query}, nil
}

// upsertStatement writes a row keyed on topic. It updates the same columns the PHP writer updated, and
// leaves created_at as it was, so the first write's creation time survives a redelivery.
func upsertStatement(table string) (string, error) {
	if !tableRE.MatchString(table) {
		return "", fmt.Errorf("table %q must be a bare table name (letters, digits, underscore)", table)
	}
	return "INSERT INTO `" + table + "` (utc, topic, dashboard_id, widget_id, title, value, source, created_at, updated_at)" +
		" VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)" +
		" ON DUPLICATE KEY UPDATE utc = VALUES(utc), dashboard_id = VALUES(dashboard_id)," +
		" widget_id = VALUES(widget_id), title = VALUES(title), value = VALUES(value)," +
		" source = VALUES(source), updated_at = VALUES(updated_at)", nil
}

// Upsert writes one row. Timestamps are UTC.
func (s *MySQLSink) Upsert(ctx context.Context, row Row) error {
	now := time.Now().UTC()
	if _, err := s.db.ExecContext(ctx, s.query,
		row.UTC, row.Topic, row.DashboardID, row.WidgetID, row.Title, row.Value, row.Source, now, now,
	); err != nil {
		return fmt.Errorf("upsert %s in %s: %w", row.Topic, s.table, err)
	}
	return nil
}

// Close releases the connection pool.
func (s *MySQLSink) Close() error { return s.db.Close() }

// NewHandlers opens one sink per configured indicator table and returns the handlers this package
// implements. Every failure happens before the first result is read, and the returned close function
// releases what was opened. Two pipelines naming one handler for different tables are refused, since
// the choice between them would be silent.
func NewHandlers(ctx context.Context, app config.Application) (map[string]jobs.Handler, func() error, error) {
	handlers := make(map[string]jobs.Handler)
	var opened []*MySQLSink
	closeAll := func() error {
		var first error
		for _, sink := range opened {
			if err := sink.Close(); err != nil && first == nil {
				first = err
			}
		}
		return first
	}
	if len(app.Pipelines) == 0 {
		return handlers, closeAll, nil
	}

	tableOf := map[string]string{}
	for _, pipeline := range app.Pipelines {
		for _, name := range pipeline.Handlers {
			if name != CloudHandler && name != SeriesHandler {
				continue
			}
			if table, taken := tableOf[name]; taken && table != pipeline.Table {
				return nil, closeAll, fmt.Errorf("handler %q is configured by two pipelines writing different tables (%q and %q); give each pipeline its own handler", name, table, pipeline.Table)
			}
			tableOf[name] = pipeline.Table
		}
	}
	for name, table := range tableOf {
		dsn, err := app.Database.DSN()
		if err != nil {
			return nil, closeAll, err
		}
		sink, err := OpenMySQL(ctx, dsn, table)
		if err != nil {
			return nil, closeAll, err
		}
		opened = append(opened, sink)
		handlers[name] = Handler{Sink: sink}
	}
	return handlers, closeAll, nil
}
