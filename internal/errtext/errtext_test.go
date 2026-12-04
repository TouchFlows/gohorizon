package errtext

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestClipBoundsAPublishedFailure(t *testing.T) {
	t.Run("a failure that fits is untouched", func(t *testing.T) {
		short := "gohorizon/laravel adapter is unavailable: exit status 1: Could not open input file: artisan"
		if got := Clip(short); got != short {
			t.Errorf("Clip = %q, want the failure unchanged", got)
		}
	})

	// The boundary is not off by one in either direction: a failure of exactly the limit is
	// published as it is, and anything longer is cut and marked.
	exact := strings.Repeat("x", Limit)
	if got := Clip(exact); got != exact {
		t.Errorf("Clip = %q, want a failure of exactly the limit unchanged", got)
	}

	long := strings.Repeat("x", Limit+50)
	if got, want := Clip(long), strings.Repeat("x", Limit)+"…"; got != want {
		t.Errorf("Clip = %q, want the first %d runes and an ellipsis", got, Limit)
	}

	// The cut lands on a character boundary: half a rune is a broken payload for every
	// client that prints it.
	wide := strings.Repeat("é", Limit+10)
	clipped := Clip(wide)
	if !utf8.ValidString(clipped) {
		t.Errorf("Clip = %q, want valid UTF-8 after the cut", clipped)
	}
	if runes := []rune(clipped); len(runes) != Limit+1 || runes[Limit] != '…' {
		t.Errorf("Clip = %d runes, want %d and an ellipsis", len(runes), Limit+1)
	}
}
