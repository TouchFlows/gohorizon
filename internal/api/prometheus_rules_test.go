package api

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	yaml "github.com/knadh/koanf/parsers/yaml"
)

// The shipped rules and the runbook they point at, relative to this package's directory. The
// point of reading them from disk is that the files an operator deploys are the ones under test
// (docs/adr/0014).
const (
	alertingRulesPath     = "../../deployments/prometheus/gohorizon.rules.yml"
	alertingRulesTestPath = "../../deployments/prometheus/gohorizon.rules.test.yml"
	runbookPath           = "../../docs/runbook.md"
)

// alertMetricPattern is how a rule's expression is scanned for the samples it names: every
// gohorizon_* token in it has to be a family this service actually writes.
var alertMetricPattern = regexp.MustCompile(`\bgohorizon_[a-z0-9_]+`)

// alertingRule is the part of a rule the tests check: the expression that has to name real
// samples, and the annotations an operator follows.
type alertingRule struct {
	Alert    string
	Expr     string
	For      string
	Severity string
	Summary  string
	Runbook  string
	// Annotations are all of them, because the promtool cases have to repeat the whole set:
	// promtool compares annotations exactly, so the two files are kept in step by a test rather
	// than by whoever edits a summary next.
	Annotations map[string]string
}

// promtoolCase is one alert_rule_test entry: the alert it names and the annotation sets it expects
// from the alerts that fire. An empty set is a "nothing fires" case, which pins nothing here.
type promtoolCase struct {
	Alert       string
	Expectation []map[string]string
}

// loadAlertingRules reads the shipped rule file. YAML decoding goes through the parser the
// configuration already depends on, so the test adds no dependency of its own.
func loadAlertingRules(t *testing.T) []alertingRule {
	t.Helper()

	data, err := os.ReadFile(alertingRulesPath)
	if err != nil {
		t.Fatalf("read %s: %v", alertingRulesPath, err)
	}
	document, err := yaml.Parser().Unmarshal(data)
	if err != nil {
		t.Fatalf("parse %s: %v", alertingRulesPath, err)
	}

	var rules []alertingRule
	for _, group := range asSlice(t, document["groups"]) {
		for _, entry := range asSlice(t, asMap(t, group)["rules"]) {
			rule := asMap(t, entry)
			labels := asMap(t, rule["labels"])
			annotations := asMap(t, rule["annotations"])
			rules = append(rules, alertingRule{
				Alert:       asString(t, rule["alert"]),
				Expr:        asString(t, rule["expr"]),
				For:         asString(t, rule["for"]),
				Severity:    asString(t, labels["severity"]),
				Summary:     asString(t, annotations["summary"]),
				Runbook:     asString(t, annotations["runbook"]),
				Annotations: stringMap(t, annotations),
			})
		}
	}
	if len(rules) == 0 {
		t.Fatalf("%s has no rules", alertingRulesPath)
	}
	return rules
}

// TestAlertingRulesNameOnlyTheSamplesThisServiceWrites is the half a rule file usually gets wrong
// after a rename: an expression that names a family the exporter no longer writes silently never
// fires. The scrape rendered here is the ground truth.
func TestAlertingRulesNameOnlyTheSamplesThisServiceWrites(t *testing.T) {
	exposed := map[string]bool{}
	for _, line := range strings.Split(exposition(prometheusReport(), time.Unix(1763600000, 0)), "\n") {
		if !strings.HasPrefix(line, "# TYPE ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 3 {
			exposed[fields[2]] = true
		}
	}

	for _, rule := range loadAlertingRules(t) {
		metrics := alertMetricPattern.FindAllString(rule.Expr, -1)
		if len(metrics) == 0 {
			t.Errorf("%s: expression %q names no sample", rule.Alert, rule.Expr)
			continue
		}
		for _, metric := range metrics {
			if !exposed[metric] {
				t.Errorf("%s: expression names %s, which /metrics does not write", rule.Alert, metric)
			}
		}
	}
}

// TestAlertingRulesCanBeActedOn checks the parts an operator depends on and a validator would
// not: a debounce-safe hold time, a severity a routing tree can match, a summary, and a runbook
// section that exists and says what to do.
func TestAlertingRulesCanBeActedOn(t *testing.T) {
	runbook := readRunbook(t)
	sections := runbookSections(runbook)

	// The one rule whose state is shorter than a hold: a renewal that cannot confirm ownership
	// stops its workers at the fence allowance, so a hold would outlive it. The loss itself is no
	// longer one of these: it is read from the durable record, whose age makes a hold meaningful.
	// See the check below for what the rule carries instead.
	noHold := map[string]bool{
		"GoHorizonSupervisorLockUnconfirmed": true,
	}

	want := map[string]bool{
		"GoHorizonCapabilitiesReadOnly":            false,
		"GoHorizonCapabilitiesReadsFailing":        false,
		"GoHorizonCapabilitiesReadOnlyTooLong":     false,
		"GoHorizonCapabilitiesContradiction":       false,
		"GoHorizonCapabilitiesLoopStale":           false,
		"GoHorizonQueuesLoopStale":                 false,
		"GoHorizonQueuesSamplesFailing":            false,
		"GoHorizonQueueBacklogStale":               false,
		"GoHorizonSupervisorLockUnconfirmed":       false,
		"GoHorizonSupervisorLockLost":              false,
		"GoHorizonSupervisorRestartLoop":           false,
		"GoHorizonPoolBelowDesired":                false,
		"GoHorizonWorkersCrashLooping":             false,
		"GoHorizonUnitBroken":                      false,
		"GoHorizonJobsDiscarding":                  false,
		"GoHorizonJobsDeadLettered":                false,
		"GoHorizonJobsDeadLetterBacklog":           false,
		"GoHorizonJobsDeadLetterBacklogUnreadable": false,
		"GoHorizonRouterStopped":                   false,
		"GoHorizonRouterReadsFailing":              false,
		"GoHorizonRouterLoopStale":                 false,
		"GoHorizonRouterBacklog":                   false,
		"GoHorizonRouterPendingUnreadable":         false,
		"GoHorizonStreamBacklogStale":              false,
		"GoHorizonStreamJobStuck":                  false,
		"GoHorizonStreamUnreadable":                false,
	}
	for _, rule := range loadAlertingRules(t) {
		seen, known := want[rule.Alert]
		if !known {
			t.Errorf("unexpected rule %q: the states are the descriptor's (read-only, failing reads, its age, the contradiction, a stale loop), the queue's (a stale loop, failing samples, an aged backlog), the pool's (a lost lock, an unconfirmed renewal, a restart loop, a short pool, a crash loop), the router's (stopped, failing reads, a stale loop, a pending backlog, an unreadable pending count), a watched unit's (a broken unit) and a watched stream's (an aged backlog, a stuck job, unreadable)", rule.Alert)
			continue
		}
		if seen {
			t.Errorf("%s: declared twice", rule.Alert)
		}
		want[rule.Alert] = true

		// A minute of hold is what keeps a single slow read out of an alert. The unconfirmed
		// renewal is the one exception and it is stated rather than implied: the state it
		// describes ends by itself, so a hold would outlive it and the rule could never fire. Its
		// debounce is in the state instead -- two renewals before the streak can -- and that is
		// pinned by a promtool case. The loss keeps a hold because its durable record lasts
		// fifteen minutes.
		if hold, err := time.ParseDuration(rule.For); noHold[rule.Alert] {
			if rule.For != "" {
				t.Errorf("%s: for = %q, want none: the state lasts seconds, so a hold would outlive it", rule.Alert, rule.For)
			}
		} else if err != nil || hold < time.Minute {
			t.Errorf("%s: for = %q, want at least a minute so a single slow read cannot fire it", rule.Alert, rule.For)
		}
		if rule.Severity != "warning" && rule.Severity != "critical" {
			t.Errorf("%s: severity = %q, want warning or critical", rule.Alert, rule.Severity)
		}
		if strings.TrimSpace(rule.Summary) == "" {
			t.Errorf("%s: no summary annotation", rule.Alert)
		}

		// The fragment is the heading, lowercased the way a Markdown anchor resolves: an alert
		// whose link lands nowhere is an alert with no instruction.
		if fragment := "#" + strings.ToLower(rule.Alert); !strings.HasSuffix(rule.Runbook, fragment) {
			t.Errorf("%s: runbook = %q, want it to end with %q", rule.Alert, rule.Runbook, fragment)
		}
		body, ok := sections[rule.Alert]
		if !ok {
			t.Errorf("%s: %s has no %q section", rule.Alert, runbookPath, rule.Alert)
			continue
		}
		for _, marker := range []string{"**Means:**", "**Do:**"} {
			if !strings.Contains(body, marker) {
				t.Errorf("%s: section has no %s line", rule.Alert, marker)
			}
		}
	}

	for alert, seen := range want {
		if !seen {
			t.Errorf("%s: in the expected states but not in %s", alert, alertingRulesPath)
		}
	}
}

// TestAlertingRulesCoverTheAgeFromTheDescriptor is the point of shipping the rules with the
// metrics: the read-only age has an expression an operator can copy, computed from the instant
// the transition stamped, rather than a gauge everyone has to guess how to use.
func TestAlertingRulesCoverTheAgeFromTheDescriptor(t *testing.T) {
	ageRule, found := "", false
	for _, rule := range loadAlertingRules(t) {
		if strings.Contains(rule.Expr, metricCapsReadOnlySince) {
			ageRule, found = rule.Expr, true
		}
	}
	if !found {
		t.Fatalf("no rule uses %s", metricCapsReadOnlySince)
	}
	for _, want := range []string{"time()", "time() - " + metricCapsReadOnlySince, metricCapsReadOnlySince + " > 0"} {
		if !strings.Contains(ageRule, want) {
			t.Errorf("age expression %q has no %q", ageRule, want)
		}
	}

	body := exposition(prometheusReport(), time.Unix(1763600000, 0))
	if !strings.Contains(body, "# TYPE "+metricCapsReadOnlySince+" gauge") {
		t.Errorf("/metrics does not publish %s", metricCapsReadOnlySince)
	}
}

// TestLoopStaleLeavesANeverAnsweredLoopToReadOnly pins the guard on the stale rule. last_success
// is 0 until a read answers, and a deployment whose reads never answered is read-only, which the
// read-only alert already reports: comparing an age from zero would alert twice on one cause and
// state an age nothing measured. The runbook has to say which alert owns that case, or the two
// rules read as one gap (docs/adr/0014).
func TestLoopStaleLeavesANeverAnsweredLoopToReadOnly(t *testing.T) {
	sections := runbookSections(readRunbook(t))

	for _, rule := range loadAlertingRules(t) {
		if rule.Alert != "GoHorizonCapabilitiesLoopStale" {
			continue
		}
		if !strings.Contains(rule.Expr, metricCapsLastSuccess+" > 0") {
			t.Errorf("expression %q has no %s > 0 guard: a loop that never answered has no age", rule.Expr, metricCapsLastSuccess)
		}
		if !strings.Contains(rule.Expr, "time() - "+metricCapsLastSuccess) {
			t.Errorf("expression %q does not compare the instant's age", rule.Expr)
		}
		if body := sections[rule.Alert]; !strings.Contains(body, "GoHorizonCapabilitiesReadOnly") {
			t.Errorf("runbook section %q does not name the alert that covers a loop which never answered", rule.Alert)
		}
		return
	}
	t.Fatal("GoHorizonCapabilitiesLoopStale is missing")
}

// TestAlertingRulesHavePromtoolCases keeps the shipped rules covered by the shipped promtool tests:
// a new or renamed alert with no case there would pass promtool's syntax check and prove nothing
// about when it fires, which is the half a rule file gets wrong (docs/adr/0014).
func TestAlertingRulesHavePromtoolCases(t *testing.T) {
	data, err := os.ReadFile(alertingRulesTestPath)
	if err != nil {
		t.Fatalf("read %s: %v", alertingRulesTestPath, err)
	}
	cases := string(data)

	for _, rule := range loadAlertingRules(t) {
		if !strings.Contains(cases, "alertname: "+rule.Alert+"\n") {
			t.Errorf("%s has no promtool case for %s", alertingRulesTestPath, rule.Alert)
		}
	}
}

// TestPromtoolCasesRepeatTheRuleAnnotations keeps the one unavoidable duplication honest.
// promtool compares an alert's annotations exactly, so an expectation without them means "this
// alert has none" and every positive case fails; the wording therefore appears in both files.
// It cannot drift: a summary or runbook link edited in one file and not the other fails here
// before CI gets as far as promtool (docs/adr/0014).
func TestPromtoolCasesRepeatTheRuleAnnotations(t *testing.T) {
	annotations := map[string]map[string]string{}
	for _, rule := range loadAlertingRules(t) {
		annotations[rule.Alert] = rule.Annotations
	}

	checked := 0
	for _, testCase := range loadPromtoolCases(t) {
		expected, known := annotations[testCase.Alert]
		if !known {
			t.Errorf("%s: a case names %q, which %s does not declare", alertingRulesTestPath, testCase.Alert, alertingRulesPath)
			continue
		}
		for _, expectation := range testCase.Expectation {
			checked++
			if !maps.Equal(expectation, expected) {
				t.Errorf("%s: %s expects annotations %v, want the rule's %v", alertingRulesTestPath, testCase.Alert, expectation, expected)
			}
		}
	}
	if checked == 0 {
		t.Fatalf("%s expects no alert to fire anywhere", alertingRulesTestPath)
	}
}

// loadPromtoolCases reads the alert_rule_test entries of the shipped promtool file. The cases with
// no expected alerts are kept with an empty set: they pin that nothing fires, which is a claim of
// its own but carries no annotations to compare.
func loadPromtoolCases(t *testing.T) []promtoolCase {
	t.Helper()

	data, err := os.ReadFile(alertingRulesTestPath)
	if err != nil {
		t.Fatalf("read %s: %v", alertingRulesTestPath, err)
	}
	document, err := yaml.Parser().Unmarshal(data)
	if err != nil {
		t.Fatalf("parse %s: %v", alertingRulesTestPath, err)
	}

	var cases []promtoolCase
	for _, test := range asSlice(t, document["tests"]) {
		for _, entry := range asSlice(t, asMap(t, test)["alert_rule_test"]) {
			rule := asMap(t, entry)
			testCase := promtoolCase{Alert: asString(t, rule["alertname"])}
			for _, alert := range asSlice(t, rule["exp_alerts"]) {
				testCase.Expectation = append(testCase.Expectation,
					stringMap(t, asMap(t, asMap(t, alert)["exp_annotations"])))
			}
			cases = append(cases, testCase)
		}
	}
	if len(cases) == 0 {
		t.Fatalf("%s has no alert_rule_test entries", alertingRulesTestPath)
	}
	return cases
}

func stringMap(t *testing.T, value map[string]any) map[string]string {
	t.Helper()

	out := make(map[string]string, len(value))
	for key, entry := range value {
		out[key] = asString(t, entry)
	}
	return out
}

func readRunbook(t *testing.T) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Clean(runbookPath))
	if err != nil {
		t.Fatalf("read %s: %v", runbookPath, err)
	}
	return string(data)
}

// runbookSections splits the runbook on its second-level headings, which are the alert names the
// rule file links to.
func runbookSections(runbook string) map[string]string {
	sections := map[string]string{}
	current := ""
	for _, line := range strings.Split(runbook, "\n") {
		if heading, ok := strings.CutPrefix(line, "## "); ok {
			current = strings.TrimSpace(heading)
			sections[current] = ""
			continue
		}
		if current != "" {
			sections[current] += line + "\n"
		}
	}
	return sections
}

func asMap(t *testing.T, value any) map[string]any {
	t.Helper()

	switch typed := value.(type) {
	case nil:
		return map[string]any{}
	case map[string]any:
		return typed
	case map[any]any:
		out := make(map[string]any, len(typed))
		for key, entry := range typed {
			out[asString(t, key)] = entry
		}
		return out
	default:
		t.Fatalf("value %v (%T) is not a mapping", value, value)
		return nil
	}
}

func asSlice(t *testing.T, value any) []any {
	t.Helper()

	switch typed := value.(type) {
	case nil:
		return nil
	case []any:
		return typed
	default:
		t.Fatalf("value %v (%T) is not a list", value, value)
		return nil
	}
}

func asString(t *testing.T, value any) string {
	t.Helper()

	switch typed := value.(type) {
	case nil:
		return ""
	case string:
		return typed
	default:
		t.Fatalf("value %v (%T) is not a string", value, value)
		return ""
	}
}
