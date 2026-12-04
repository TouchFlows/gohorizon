package provider

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestOpenMySQLRefusesATableThatIsNotAnIdentifier keeps configuration out of the SQL text: the
// table is quoted into the statement, so it may only be a bare identifier.
func TestOpenMySQLRefusesATableThatIsNotAnIdentifier(t *testing.T) {
	for _, table := range []string{"", "records; DROP TABLE users", "`records`", "app.records", "1records"} {
		if _, err := OpenMySQL(context.Background(), "user:pass@tcp(127.0.0.1:1)/application", table); err == nil {
			t.Errorf("OpenMySQL accepted table %q", table)
		}
	}
}

func TestOpenMySQLRefusesAnEmptyDSN(t *testing.T) {
	_, err := OpenMySQL(context.Background(), "", "provider_records")
	if err == nil || !strings.Contains(err.Error(), "dsn_env") {
		t.Fatalf("OpenMySQL = %v, want an error naming the setting", err)
	}
}

func TestOpenMySQLRefusesSomethingThatIsNotAMySQLDSN(t *testing.T) {
	_, err := OpenMySQL(context.Background(), "this is not a mysql dsn", "provider_records")
	if err == nil || !strings.Contains(err.Error(), "MySQL DSN") {
		t.Fatalf("OpenMySQL = %v, want an error saying the DSN is not MySQL", err)
	}
}

// TestOpenMySQLReportsAnUnreachableDatabase is the ping: a database that cannot be reached
// refuses startup instead of failing the first job.
func TestOpenMySQLReportsAnUnreachableDatabase(t *testing.T) {
	_, err := OpenMySQL(context.Background(), "user:pass@tcp(127.0.0.1:1)/application", "provider_records")
	if err == nil || !strings.Contains(err.Error(), "connect to the application database") {
		t.Fatalf("OpenMySQL = %v, want a connection failure", err)
	}
}

// TestMySQLSinkStoresOneRowForOneIdempotencyKey is the write the handler promises, against a
// real MariaDB. CI starts one and sets GOHORIZON_TEST_APPLICATION_DSN to a scratch schema; without
// it the test skips. The test creates its own table (GOHORIZON_TEST_APPLICATION_TABLE, default
// gohorizon_provider_records_test) and removes its row afterwards.
//
// The second write is the point: a redelivery carries the same idempotency key and different
// data, and the row must still be the first delivery's (docs/adr/0015 item 2).
func TestMySQLSinkStoresOneRowForOneIdempotencyKey(t *testing.T) {
	dsn := os.Getenv("GOHORIZON_TEST_APPLICATION_DSN")
	if dsn == "" {
		t.Skip("set GOHORIZON_TEST_APPLICATION_DSN to run the MySQL sink against a real database")
	}
	table := os.Getenv("GOHORIZON_TEST_APPLICATION_TABLE")
	if table == "" {
		table = "gohorizon_provider_records_test"
	}
	if !tableRE.MatchString(table) {
		t.Fatalf("GOHORIZON_TEST_APPLICATION_TABLE %q must be a bare table name", table)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// The fixture owns its own DDL: the service's user must not have any, which is why the
	// table is created here rather than by the sink (docs/adr/0015 item 1).
	fixture, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatalf("open the fixture connection: %v", err)
	}
	defer fixture.Close()
	if _, err := fixture.ExecContext(ctx, "CREATE TABLE IF NOT EXISTS `"+table+"` ("+
		"idempotency_key VARCHAR(200) NOT NULL PRIMARY KEY,"+
		"source VARCHAR(200) NOT NULL,"+
		"record_id VARCHAR(200) NOT NULL,"+
		"payload JSON NOT NULL,"+
		"observed_at DATETIME(6) NOT NULL"+
		")"); err != nil {
		t.Fatalf("create the fixture table: %v", err)
	}

	key := "gohorizon-test:" + strconv.FormatInt(time.Now().UnixNano(), 36)
	cleanup := func() {
		removeCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		_, _ = fixture.ExecContext(removeCtx, "DELETE FROM `"+table+"` WHERE idempotency_key = ?", key)
	}
	cleanup()
	defer cleanup()

	sink, err := OpenMySQL(ctx, dsn, table)
	if err != nil {
		t.Fatalf("OpenMySQL: %v", err)
	}
	defer sink.Close()

	observedAt := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	first := Record{
		IdempotencyKey: key,
		Source:         "provider-a",
		RecordID:       "12345",
		Data:           json.RawMessage(`{"total":420}`),
		ObservedAt:     observedAt,
	}
	if err := sink.Store(ctx, first); err != nil {
		t.Fatalf("the first Store: %v", err)
	}

	// The redelivery: same key, different data. It must not overwrite the delivered row.
	redelivery := first
	redelivery.Data = json.RawMessage(`{"total":999}`)
	redelivery.ObservedAt = observedAt.Add(time.Hour)
	if err := sink.Store(ctx, redelivery); err != nil {
		t.Fatalf("the second Store: %v", err)
	}

	var count int
	if err := fixture.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM `"+table+"` WHERE idempotency_key = ?", key).Scan(&count); err != nil {
		t.Fatalf("count the rows: %v", err)
	}
	if count != 1 {
		t.Fatalf("rows for the key = %d, want exactly one", count)
	}

	var (
		source, recordID string
		payload          []byte
		storedAt         time.Time
	)
	if err := fixture.QueryRowContext(ctx,
		"SELECT source, record_id, payload, observed_at FROM `"+table+"` WHERE idempotency_key = ?", key,
	).Scan(&source, &recordID, &payload, &storedAt); err != nil {
		t.Fatalf("read the row back: %v", err)
	}
	if source != "provider-a" || recordID != "12345" {
		t.Errorf("row = %s/%s, want provider-a/12345", source, recordID)
	}
	// A JSON column is returned normalised, so the comparison is on the document, not its bytes.
	var stored map[string]int
	if err := json.Unmarshal(payload, &stored); err != nil {
		t.Fatalf("decode the stored payload %s: %v", payload, err)
	}
	if stored["total"] != 420 {
		t.Errorf("payload = %s, want the first delivery's {\"total\":420}", payload)
	}
	if !storedAt.Equal(observedAt.Truncate(time.Microsecond)) {
		t.Errorf("observed_at = %v, want the first delivery's %v", storedAt, observedAt)
	}
}

// TestInsertStatementIsAnIdempotentUpsert is the write itself, without a database: the
// columns are the documented schema, and the ON DUPLICATE KEY clause is the no-op that
// makes a redelivery leave the first row untouched (docs/adr/0015 item 2).
func TestInsertStatementIsAnIdempotentUpsert(t *testing.T) {
	statement, err := insertStatement("provider_records")
	if err != nil {
		t.Fatalf("insertStatement: %v", err)
	}

	want := "INSERT INTO `provider_records` (idempotency_key, source, record_id, payload, observed_at)" +
		" VALUES (?, ?, ?, ?, ?)" +
		" ON DUPLICATE KEY UPDATE idempotency_key = idempotency_key"
	if statement != want {
		t.Errorf("statement =\n%s\nwant\n%s", statement, want)
	}

	// The update assigns the existing row's own key to itself, so a duplicate changes no
	// column: "UPDATE idempotency_key = idempotency_key" is the whole no-op.
	if !strings.Contains(statement, "ON DUPLICATE KEY UPDATE idempotency_key = idempotency_key") {
		t.Error("the statement is not a no-op on a duplicate")
	}
}
