//go:build unix

package process

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func TestResolveRunAsEmptyMeansNoSwitch(t *testing.T) {
	got, err := ResolveRunAs("")
	if err != nil || got != nil {
		t.Fatalf("empty name = (%v, %v), want (nil, nil)", got, err)
	}
}

func TestResolveRunAsRefusesRootAndBadNames(t *testing.T) {
	for _, name := range []string{"root", "Www-Data", "-x", "a b", "name;rm"} {
		if _, err := ResolveRunAs(name); err == nil {
			t.Errorf("ResolveRunAs(%q) accepted, want refusal", name)
		}
	}
}

func TestResolveRunAsUnknownAccountIsNamed(t *testing.T) {
	_, err := ResolveRunAs("gohorizon-no-such-account")
	if err == nil || !strings.Contains(err.Error(), "gohorizon-no-such-account") {
		t.Fatalf("error = %v, want one naming the account", err)
	}
}

func TestResolveRunAsNobody(t *testing.T) {
	r, err := ResolveRunAs("nobody")
	if err != nil {
		t.Skipf("no nobody account here: %v", err)
	}
	if r.UID == 0 || r.GID == 0 {
		t.Fatalf("nobody resolved to uid %d gid %d", r.UID, r.GID)
	}
	if r.Name != "nobody" || r.Home == "" {
		t.Fatalf("unexpected resolution: %+v", r)
	}
}

const statusWithCaps = "Name:\tx\nCapInh:\t0000000000000000\nCapEff:\t%s\nCapBnd:\t0000000000000000\n"

func TestCheckCapabilitiesNamesMissingBits(t *testing.T) {
	full := strings.Repeat("f", 16)
	if err := checkCapabilities(strings.Replace(statusWithCaps, "%s", full, 1)); err != nil {
		t.Fatalf("full capabilities refused: %v", err)
	}

	none := checkCapabilities(strings.Replace(statusWithCaps, "%s", strings.Repeat("0", 16), 1))
	for _, want := range []string{"CAP_SETGID", "CAP_SETUID", "CAP_KILL"} {
		if none == nil || !strings.Contains(none.Error(), want) {
			t.Fatalf("error %v does not name %s", none, want)
		}
	}

	// CAP_SETUID is bit 7 and CAP_SETGID is bit 6: 0xc0. Without CAP_KILL (bit 5) the error names only it.
	partial := checkCapabilities(strings.Replace(statusWithCaps, "%s", "00000000000000c0", 1))
	if partial == nil || !strings.Contains(partial.Error(), "CAP_KILL") || strings.Contains(partial.Error(), "CAP_SETUID") {
		t.Fatalf("partial error = %v, want only CAP_KILL named", partial)
	}
}

func TestCheckCapabilitiesRejectsUnreadableStatus(t *testing.T) {
	if err := checkCapabilities("Name:\tx\n"); err == nil {
		t.Fatal("status without CapEff accepted")
	}
}

func TestApplyRunAsEnvironmentIsAllowList(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("switching accounts needs root")
	}
	r, err := ResolveRunAs("nobody")
	if err != nil {
		t.Skipf("no nobody account: %v", err)
	}
	t.Setenv("GOHORIZON_TEST_SECRET", "must-not-leak")
	spec := LaunchSpec{Env: []string{"WORKER_ONLY=yes"}, RunAs: r}
	cmd := exec.Command("/usr/bin/env")
	applyRunAs(cmd, spec.RunAs, spec.Env)

	joined := strings.Join(cmd.Env, "\n")
	if strings.Contains(joined, "GOHORIZON_TEST_SECRET") {
		t.Fatalf("supervisor secret reached the worker:\n%s", joined)
	}
	for _, want := range []string{"USER=nobody", "LOGNAME=nobody", "WORKER_ONLY=yes", "HOME=" + r.Home} {
		if !strings.Contains(joined, want) {
			t.Errorf("worker env missing %q", want)
		}
	}
}

func TestApplyRunAsStartsWorkerAsAccount(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("switching accounts needs root")
	}
	r, err := ResolveRunAs("nobody")
	if err != nil {
		t.Skipf("no nobody account: %v", err)
	}
	cmd := exec.Command("/usr/bin/id", "-u")
	applyRunAs(cmd, r, nil)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("running id as nobody: %v", err)
	}
	if got, _ := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 32); uint32(got) != r.UID {
		t.Fatalf("worker ran as uid %s, want %d", strings.TrimSpace(string(out)), r.UID)
	}

	// Supplementary groups are the account's own, not the supervisor's (root's group 0 here).
	gcmd := exec.Command("/usr/bin/id", "-G")
	applyRunAs(gcmd, r, nil)
	groups, err := gcmd.Output()
	if err != nil {
		t.Fatalf("running id -G as nobody: %v", err)
	}
	for _, g := range strings.Fields(string(groups)) {
		if g == "0" {
			t.Fatalf("worker kept the root group: %s", groups)
		}
	}
}

func TestRefuseGroupRules(t *testing.T) {
	const supervisor = 4343 // not a privileged group name on any host this runs on
	cases := []struct {
		name    string
		gid     uint32
		primary bool
		wantErr bool
	}{
		{"root group", 0, false, true},
		{"root group as primary", 0, true, true},
		{"supervisor's primary group", supervisor, true, true},
		{"shared supplementary group with the supervisor", supervisor, false, false},
		{"unrelated group", 4242, true, false},
	}
	for _, c := range cases {
		err := refuseGroup("acct", c.gid, c.primary, supervisor)
		if (err != nil) != c.wantErr {
			t.Errorf("%s: err = %v, want refusal %v", c.name, err, c.wantErr)
		}
	}
}
