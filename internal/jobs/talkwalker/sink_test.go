package talkwalker

import (
	"context"
	"database/sql"
	"os"
	"strconv"
	"testing"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

// TestMySQLSinkUpsertsOneRowPerTopic runs the sink against a real database. The DSN needs rights to
// create and drop a table, because the test makes its own copy of the indicator table and removes it
// afterwards. It skips without GOHORIZON_TEST_TALKWALKER_DSN.
func TestMySQLSinkUpsertsOneRowPerTopic(t *testing.T) {
	dsn := os.Getenv("GOHORIZON_TEST_TALKWALKER_DSN")
	if dsn == "" {
		t.Skip("set GOHORIZON_TEST_TALKWALKER_DSN to run the indicator sink against a real database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	table := "tw_test_" + strconv.FormatInt(time.Now().UnixNano(), 36)
	fixture, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatalf("open the fixture connection: %v", err)
	}
	defer fixture.Close()
	if _, err := fixture.ExecContext(ctx, "CREATE TABLE `"+table+"` ("+
		"`utc` bigint(20) NOT NULL,"+
		"`topic` varchar(255) NOT NULL,"+
		"`dashboard_id` varchar(255) DEFAULT NULL,"+
		"`widget_id` varchar(255) DEFAULT NULL,"+
		"`title` varchar(100) DEFAULT NULL,"+
		"`value` mediumtext NOT NULL,"+
		"`created_at` timestamp NULL DEFAULT NULL,"+
		"`updated_at` timestamp NULL DEFAULT NULL,"+
		"`source` varchar(100) DEFAULT NULL,"+
		"PRIMARY KEY (`topic`)"+
		") ENGINE=InnoDB DEFAULT CHARSET=utf8mb4"); err != nil {
		t.Fatalf("create the test table: %v", err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		_, _ = fixture.ExecContext(cleanup, "DROP TABLE IF EXISTS `"+table+"`")
	})

	sink, err := OpenMySQL(ctx, dsn, table)
	if err != nil {
		t.Fatalf("OpenMySQL: %v", err)
	}
	t.Cleanup(func() { _ = sink.Close() })

	first := Row{UTC: 100, Topic: "dash-widget", Value: `{"n":1}`}
	if err := sink.Upsert(ctx, first); err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	var createdFirst string
	if err := fixture.QueryRowContext(ctx, "SELECT CAST(created_at AS CHAR) FROM `"+table+"` WHERE topic = ?", "dash-widget").Scan(&createdFirst); err != nil {
		t.Fatalf("read created_at: %v", err)
	}

	second := Row{UTC: 200, Topic: "dash-widget", Value: `{"n":2}`}
	if err := sink.Upsert(ctx, second); err != nil {
		t.Fatalf("second upsert: %v", err)
	}

	var rows int
	if err := fixture.QueryRowContext(ctx, "SELECT COUNT(*) FROM `"+table+"`").Scan(&rows); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if rows != 1 {
		t.Fatalf("rows = %d after two upserts of one topic, want 1", rows)
	}
	var utc int64
	var value, createdSecond string
	if err := fixture.QueryRowContext(ctx, "SELECT utc, value, CAST(created_at AS CHAR) FROM `"+table+"` WHERE topic = ?", "dash-widget").Scan(&utc, &value, &createdSecond); err != nil {
		t.Fatalf("read the row: %v", err)
	}
	if utc != 200 || value != `{"n":2}` {
		t.Fatalf("row = utc %d value %s, want the second upsert's", utc, value)
	}
	if createdSecond != createdFirst {
		t.Fatalf("created_at moved from %s to %s on a redelivery", createdFirst, createdSecond)
	}
}
