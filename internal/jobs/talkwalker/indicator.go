// Package talkwalker holds the native handlers for the Talkwalker results an application used to
// write itself through WriteToGaleraCluster. The first slice is the cloud and series tables, which
// share one shape and one primary key, topic. Their transformation moves here from the PHP job: the
// dashboard and widget are read from the topic when the producer does not name them.
package talkwalker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/gohorizon/gohorizon/pkg/jobs"
)

const (
	// CloudHandler routes a cloud result to its pipeline's table, which holds the same columns as
	// series.
	CloudHandler = "talkwalker.cloud"
	// SeriesHandler routes a series result to its pipeline's table.
	SeriesHandler = "talkwalker.series"
)

// The widths the application's tables declare: topic and the identifiers are varchar(255), title and
// source varchar(100). They are counted in characters, as MariaDB counts them.
const (
	maxTopicChars  = 255
	maxIDChars     = 255
	maxTitleChars  = 100
	maxSourceChars = 100
)

// Indicator is the payload of one cloud or series result. The producer sends what it read and
// whatever it knows of the dashboard and widget; the handler derives the rest.
type Indicator struct {
	// UTC is the result's time as the source gave it, in seconds.
	UTC   int64   `json:"utc"`
	Topic string  `json:"topic"`
	Title *string `json:"title"`
	// Value is the result itself. It is stored as compact JSON text.
	Value json.RawMessage `json:"value"`
	// Dashboard and Widget are the identifiers the producer knows. When absent, the handler reads them
	// from the topic, which is how the PHP writer named them.
	Dashboard *string `json:"dashboard"`
	Widget    *string `json:"widget"`
	Source    *string `json:"source"`
}

// Row is what the sink writes to one indicator table.
type Row struct {
	UTC         int64
	Topic       string
	DashboardID *string
	WidgetID    *string
	Title       *string
	Value       string
	Source      *string
}

// Sink writes one row. Its write is an upsert on topic, so a redelivery leaves the row the same
// result would write.
type Sink interface {
	Upsert(ctx context.Context, row Row) error
}

// Handler is one indicator table's handler. It has no state beyond its sink.
type Handler struct {
	Sink Sink
}

// Handle checks the payload and writes its row. Any error leaves the delivery unacknowledged, so it
// is retried, and the upsert makes the retry a no-op on the row.
func (h Handler) Handle(ctx context.Context, envelope jobs.Envelope) error {
	if h.Sink == nil {
		return errors.New("the handler has no sink")
	}
	row, err := decode(envelope.Payload)
	if err != nil {
		return err
	}
	return h.Sink.Upsert(ctx, row)
}

// ValidatePayload refuses a payload before the runner calls Handle, so a result no delivery can store
// is discarded rather than retried (docs/architecture/open-core-design.md §10.10).
func (h Handler) ValidatePayload(raw json.RawMessage) error {
	_, err := decode(raw)
	return err
}

// decode checks the payload against the tables' widths and derives the row. Derivation is in Go so the
// write is the same whatever producer sends the payload.
func decode(raw json.RawMessage) (Row, error) {
	var indicator Indicator
	if err := json.Unmarshal(raw, &indicator); err != nil {
		return Row{}, fmt.Errorf("decode payload: %w", err)
	}
	if indicator.UTC < 0 {
		return Row{}, fmt.Errorf("payload utc is %d, which is before the epoch", indicator.UTC)
	}
	if indicator.Topic == "" {
		return Row{}, errors.New("payload requires topic")
	}
	if n := utf8.RuneCountInString(indicator.Topic); n > maxTopicChars {
		return Row{}, fmt.Errorf("payload topic is %d characters, longer than the %d the table holds", n, maxTopicChars)
	}
	if err := maxChars("title", indicator.Title, maxTitleChars); err != nil {
		return Row{}, err
	}
	if err := maxChars("source", indicator.Source, maxSourceChars); err != nil {
		return Row{}, err
	}
	if err := maxChars("dashboard", indicator.Dashboard, maxIDChars); err != nil {
		return Row{}, err
	}
	if err := maxChars("widget", indicator.Widget, maxIDChars); err != nil {
		return Row{}, err
	}
	if len(indicator.Value) == 0 {
		return Row{}, errors.New("payload requires value")
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, indicator.Value); err != nil {
		return Row{}, fmt.Errorf("payload value is not JSON: %w", err)
	}

	dashboard, widget := indicator.Dashboard, indicator.Widget
	if dashboard == nil || widget == nil {
		// The topic is "dashboard-widget"; a topic with more dashes keeps only the first two parts, as the
		// PHP writer's explode and array_pad did.
		parts := strings.Split(indicator.Topic, "-")
		if dashboard == nil {
			dashboard = &parts[0]
		}
		if widget == nil && len(parts) > 1 {
			widget = &parts[1]
		}
	}

	return Row{
		UTC:         indicator.UTC,
		Topic:       indicator.Topic,
		DashboardID: dashboard,
		WidgetID:    widget,
		Title:       indicator.Title,
		Value:       compact.String(),
		Source:      indicator.Source,
	}, nil
}

func maxChars(field string, value *string, limit int) error {
	if value == nil {
		return nil
	}
	if n := utf8.RuneCountInString(*value); n > limit {
		return fmt.Errorf("payload %s is %d characters, longer than the %d the table holds", field, n, limit)
	}
	return nil
}
