package config

import (
	"strings"
	"testing"
)

// exampleProcess is a valid external worker. Its name and command are neutral examples; the core
// never reads what the command does.
const exampleProcess = `
    processes:
      - name: example-worker
        kind: external
        command: [/usr/bin/php, /var/www/application/artisan, example:consume]
        working_dir: /var/www/application
        env: [GOHORIZON_APPLICATION, APP_ENV]
        restart: always
        backoff: 5
        stop_signal: SIGTERM
        stop_grace: 90
        heartbeat: example-worker
`

func TestAValidExternalProcessParses(t *testing.T) {
	cfg, err := parseValidate(t, minimal+exampleProcess)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	procs := cfg.Application().Processes
	if len(procs) != 1 {
		t.Fatalf("processes = %d, want 1", len(procs))
	}
	p := procs[0]
	if p.Kind != "external" || p.Name != "example-worker" || p.Heartbeat != "example-worker" {
		t.Fatalf("process = %+v", p)
	}
	if len(p.Command) != 3 || p.Command[2] != "example:consume" {
		t.Fatalf("command = %v, want the argv list kept whole", p.Command)
	}
	if p.StopGrace != 90 || p.StopSignal != "SIGTERM" || p.Restart != "always" {
		t.Fatalf("explicit values were changed: %+v", p)
	}
}

func TestExternalProcessDefaultsFillWhatTheBlockLeavesOut(t *testing.T) {
	src := minimal + `
    processes:
      - name: example-worker
        kind: external
        command: [/usr/bin/php, /var/www/application/artisan, example:consume]
        working_dir: /var/www/application
`
	cfg, err := parseValidate(t, src)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	p := cfg.Application().Processes[0]
	if p.Restart != DefaultProcessRestart || p.StopSignal != DefaultProcessStop ||
		p.StopGrace != DefaultProcessStopGrace || p.Backoff != DefaultRestartBackoff {
		t.Fatalf("defaults = restart %q, stop %q, grace %d, backoff %d", p.Restart, p.StopSignal, p.StopGrace, p.Backoff)
	}
	if p.StopGrace != 60 {
		t.Fatalf("default stop grace = %d, want at least a minute", p.StopGrace)
	}
	if p.Heartbeat != "" {
		t.Fatalf("heartbeat = %q, want none when the block names none", p.Heartbeat)
	}
}

func TestExternalProcessProblemsAreReportedTogether(t *testing.T) {
	src := minimal + `
    processes:
      - name: Bad Name
        kind: systemd
        command: [example]
        working_dir: relative/dir
        env: [lowercase-name, DUP, DUP]
        restart: sometimes
        backoff: -1
        stop_signal: SIGKILL
        stop_grace: -5
        heartbeat: Not A Segment
`
	_, err := parseValidate(t, src)
	if err == nil {
		t.Fatal("Validate accepted a broken external process")
	}
	for _, want := range []string{
		"name: \"Bad Name\"",
		"kind: \"systemd\" is not supported",
		"command: the first element \"example\" must be an absolute path",
		"working_dir: \"relative/dir\" must be absolute",
		"env: \"lowercase-name\" is not a valid environment variable name",
		"env: \"DUP\" is listed twice",
		"restart: \"sometimes\" is not supported",
		"backoff: must be between 1",
		"stop_signal: \"SIGKILL\" is not supported",
		"stop_grace: must be between 1",
		"heartbeat: \"Not A Segment\" must match",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not report %q:\n%v", want, err)
		}
	}
}

func TestExternalProcessNeedsItsCommandAndKind(t *testing.T) {
	src := minimal + `
    processes:
      - name: example-worker
        working_dir: /var/www/application
`
	_, err := parseValidate(t, src)
	if err == nil || !strings.Contains(err.Error(), "kind: required") || !strings.Contains(err.Error(), "command: required") {
		t.Fatalf("Validate = %v, want the missing kind and command reported", err)
	}
}

func TestExternalProcessRefusesEmptyCommandElements(t *testing.T) {
	src := minimal + `
    processes:
      - name: example-worker
        kind: external
        command: [/usr/bin/php, ""]
        working_dir: /var/www/application
`
	_, err := parseValidate(t, src)
	if err == nil || !strings.Contains(err.Error(), "command[1]: must not be empty") {
		t.Fatalf("Validate = %v, want the empty argument refused", err)
	}
}

func TestExternalProcessesRunOnlyOnTheSupervisedApplication(t *testing.T) {
	// The block sits under the native tenant, which declares no supervisors.
	_, err := parseValidate(t, minimal+nativeTenant+exampleProcess)
	if err == nil || !strings.Contains(err.Error(), "external workers run only on the supervised application") {
		t.Fatalf("Validate = %v, want a process on a native application refused", err)
	}
}

func TestExternalProcessNamesAndHeartbeatsAreUnique(t *testing.T) {
	two := exampleProcess + strings.Replace(exampleProcess, "    processes:\n", "", 1)
	_, err := parseValidate(t, minimal+two)
	if err == nil || !strings.Contains(err.Error(), "is listed twice") || !strings.Contains(err.Error(), "is used by another process") {
		t.Fatalf("Validate = %v, want duplicate name and heartbeat refused", err)
	}
}
