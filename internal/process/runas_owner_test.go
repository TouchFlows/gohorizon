package process

import "testing"

func TestFilterRunAsOwnedKeepsOnlyTheAccountsWorkers(t *testing.T) {
	const prefix = "gohorizon:app:prod:sup:"
	scanned := []ProcInfo{
		{PID: 1, UID: 33, Cmdline: []string{"php", "--name=" + prefix + "aaaaaaaa"}},   // ours, right owner
		{PID: 2, UID: 1000, Cmdline: []string{"php", "--name=" + prefix + "bbbbbbbb"}}, // right name, other owner
		{PID: 3, UID: 1000, Cmdline: []string{"sleep", "30"}},                          // unrelated
	}
	owned, foreign := filterRunAsOwned(scanned, 33, prefix)
	if len(owned) != 2 || owned[0].PID != 1 || owned[1].PID != 3 {
		t.Fatalf("owned = %+v, want pids 1 and 3", owned)
	}
	if len(foreign) != 1 || foreign[0].PID != 2 {
		t.Fatalf("foreign = %+v, want pid 2 only", foreign)
	}
}
