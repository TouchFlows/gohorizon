// Package errtext bounds the error strings this service publishes. A failure from the
// application, Redis or the runtime is forwarded into a payload a person reads — the health
// report, the capabilities document, a refused action — so a command that printed a whole stack
// trace must not be reprinted whole on every screen. One bound for all of them, so two fields of
// one payload cannot be clipped at different lengths (docs/adr/0014).
package errtext

// Limit is the longest error string a published payload carries, in runes.
const Limit = 300

// Clip cuts s to Limit runes and marks the cut, so a truncated reason reads as truncated instead
// of as the whole of what failed. Runes rather than bytes: a string that ends mid-character is a
// broken payload for every client that prints it.
func Clip(s string) string {
	runes := []rune(s)
	if len(runes) <= Limit {
		return s
	}
	return string(runes[:Limit]) + "…"
}
