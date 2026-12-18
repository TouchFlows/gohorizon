package redis

import (
	"os"
	"testing"
)

// TestDeadLetterScriptIsTheContractFile keeps the runtime's script and the published contract the same text, so a
// consumer in another language runs what this runtime runs.
func TestDeadLetterScriptIsTheContractFile(t *testing.T) {
	contract, err := os.ReadFile("../../docs/architecture/contract/dead-letter.lua")
	if err != nil {
		t.Fatalf("read contract: %v", err)
	}
	if string(contract) != deadLetterLua {
		t.Fatal("the dead-letter script differs from docs/architecture/contract/dead-letter.lua; change both together")
	}
}
