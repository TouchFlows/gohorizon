package config

import (
	"strings"
	"testing"
)

// nativeTenant is a native-only application: it runs pipelines and no PHP, so it names no path, PHP
// binary or supervisors.
const nativeTenant = `
  - id: tenant-admo
    name: ADMO tenant
    environment: production
    database:
      dsn_env: GOHORIZON_TENANT_ADMO_DSN
    pipelines:
      - name: talkwalker-clouds
        handlers: [talkwalker.cloud]
        table: clouds
`

func parseValidate(t *testing.T, src string) (*Config, error) {
	t.Helper()
	cfg, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return cfg, cfg.Validate()
}

// Several native applications run beside the one supervised application, and each keeps its own
// pipelines and database.
func TestSeveralNativeApplicationsBesideTheSupervisedOne(t *testing.T) {
	src := minimal + nativeTenant + strings.Replace(nativeTenant, "tenant-admo", "tenant-other", 1)
	src = strings.Replace(src, "talkwalker-clouds", "talkwalker-series", -1)
	cfg, err := parseValidate(t, src)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if app := cfg.Application(); app == nil || app.ID != "production" {
		t.Fatalf("Application() = %+v, want the supervised production application", app)
	}
	native := cfg.NativeApplications()
	if len(native) != 2 || native[0].ID != "tenant-admo" || native[1].ID != "tenant-other" {
		t.Fatalf("NativeApplications = %v, want the two tenants in configuration order", native)
	}
}

// header is the minimal configuration up to its application list, so a test can choose which
// applications follow it.
var header = minimal[:strings.Index(minimal, "  - id: production")]

func TestTwoSupervisedApplicationsAreRefused(t *testing.T) {
	second := strings.Replace(minimal[strings.Index(minimal, "  - id: production"):], "id: production", "id: staging", 1)
	second = strings.Replace(second, "default-supervisor", "staging-supervisor", 1)
	_, err := parseValidate(t, minimal+second)
	if err == nil || !strings.Contains(err.Error(), "exactly one application must declare supervisors") {
		t.Fatalf("Validate = %v, want the one-supervised-application rule", err)
	}
}

func TestAConfigWithNoSupervisedApplicationIsRefused(t *testing.T) {
	_, err := parseValidate(t, header+nativeTenant)
	if err == nil || !strings.Contains(err.Error(), "exactly one application must declare supervisors") {
		t.Fatalf("Validate = %v, want a configuration with no supervised application refused", err)
	}
}

func TestANativeApplicationNeedsPipelinesOrSupervisors(t *testing.T) {
	bare := "\n  - id: tenant-empty\n    environment: production\n"
	_, err := parseValidate(t, minimal+bare)
	if err == nil || !strings.Contains(err.Error(), "needs supervisors (PHP-managed), pipelines or routes (native)") {
		t.Fatalf("Validate = %v, want an application with neither supervisors nor pipelines refused", err)
	}
}

// Two applications in one environment would share a Redis namespace, so the pair must be unique.
func TestApplicationNamespacesAreUniquePerEnvironment(t *testing.T) {
	_, err := parseValidate(t, minimal+nativeTenant+nativeTenant)
	if err == nil || !strings.Contains(err.Error(), "listed twice") {
		t.Fatalf("Validate = %v, want the duplicate application refused", err)
	}
}
