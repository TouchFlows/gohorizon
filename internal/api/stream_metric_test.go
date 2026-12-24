package api

import (
	"strings"
	"testing"
	"time"

	"github.com/gohorizon/gohorizon/internal/health"
)

func streamReport() health.Report {
	return health.Report{
		Streams: []health.Stream{
			{Application: "touchflows-connect", Pipeline: "unmeasured", LastSuccessAt: 1763599000, FailedReads: 2, Error: "no such stream"},
			{Application: "touchflows-connect", Pipeline: "talkwalker", LastSuccessAt: 1763599990, Depth: &health.StreamDepth{
				Unread: 4, Pending: 2, OldestUnreadAt: 1763599400, DeadLetters: 1, DeadLettered: 6,
			}},
		},
	}
}

func TestWatchedStreamIsExportedWithItsAgesAndDeadLetters(t *testing.T) {
	out := exposition(streamReport(), time.Unix(1763600000, 0))
	for _, want := range []string{
		`gohorizon_stream_jobs{application="touchflows-connect",pipeline="talkwalker",state="unread"} 4`,
		`gohorizon_stream_jobs{application="touchflows-connect",pipeline="talkwalker",state="pending"} 2`,
		`gohorizon_stream_oldest_age_seconds{application="touchflows-connect",pipeline="talkwalker",state="unread"} 600`,
		`gohorizon_stream_read_ok{application="touchflows-connect",pipeline="talkwalker"} 1`,
		`gohorizon_stream_last_success_timestamp_seconds{application="touchflows-connect",pipeline="talkwalker"} 1763599990`,
		`gohorizon_jobs_dead_lettered_total{application="touchflows-connect",pipeline="talkwalker"} 6`,
		`gohorizon_jobs_dead_letter_backlog{application="touchflows-connect",pipeline="talkwalker"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("exposition lacks %q", want)
		}
	}
	if strings.Contains(out, `gohorizon_stream_oldest_age_seconds{application="touchflows-connect",pipeline="talkwalker",state="pending"}`) {
		t.Error("an age was exported although no pending instant is known")
	}
}

func TestUnmeasuredStreamIsAFailedReadAndNeverAZeroDepth(t *testing.T) {
	out := exposition(streamReport(), time.Unix(1763600000, 0))
	if !strings.Contains(out, `gohorizon_stream_read_ok{application="touchflows-connect",pipeline="unmeasured"} 0`) {
		t.Error("the failed read is not exported")
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, `pipeline="unmeasured"`) &&
			!strings.HasPrefix(line, metricStreamReadOK) && !strings.HasPrefix(line, metricStreamLastSuccess) {
			t.Errorf("a stream that cannot be measured has a depth sample: %s", line)
		}
	}
}
