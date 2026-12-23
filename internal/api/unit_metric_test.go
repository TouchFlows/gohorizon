package api

import (
	"strings"
	"testing"
	"time"

	"github.com/gohorizon/gohorizon/internal/health"
)

func TestBrokenUnitIsExportedAsOneAndAHealthyOneAsZero(t *testing.T) {
	report := health.Report{Units: []health.Unit{
		{Name: "broken.service", Broken: true},
		{Name: "healthy.service", Broken: false},
	}}
	out := exposition(report, time.Now())
	for _, want := range []string{
		`gohorizon_unit_broken{unit="broken.service"} 1`,
		`gohorizon_unit_broken{unit="healthy.service"} 0`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("exposition lacks %q", want)
		}
	}
}

func TestUnitRestartCountIsExportedOnlyWhenTheUnitCanBeRead(t *testing.T) {
	report := health.Report{Units: []health.Unit{
		{Name: "readable.service", Readable: true, Restarts: 5},
		{Name: "unreadable.service", Readable: false, Restarts: 9},
	}}
	out := exposition(report, time.Now())
	if !strings.Contains(out, `gohorizon_unit_restarts{unit="readable.service"} 5`) {
		t.Errorf("readable unit's count missing")
	}
	if strings.Contains(out, `gohorizon_unit_restarts{unit="unreadable.service"}`) {
		t.Errorf("a stale count was exported for an unreadable unit")
	}
}
