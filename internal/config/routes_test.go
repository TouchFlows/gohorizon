package config

import (
	"strings"
	"testing"
)

// routedApp routes talkwalker.messages from the ingest stream to an external worker pipeline. The worker's
// pipeline needs no database, because GoHorizon runs no handler for it.
func routedApp(route, worker string) string {
	return `
  - id: touchflows-connect
    environment: production
    routes:
      - from: ingest
        handlers:
          talkwalker.messages: ` + route + `
    pipelines:
      - name: talkwalker
        external: true
        handlers: [` + worker + `]
`
}

func TestAValidRouteToAnExternalWorkerPasses(t *testing.T) {
	if _, err := parseValidate(t, minimal+routedApp("talkwalker", "talkwalker.messages")); err != nil {
		t.Fatalf("Validate = %v, want a valid route accepted", err)
	}
}

func TestARouteIsRefusedWhenItCannotReachAWorker(t *testing.T) {
	cases := map[string]struct {
		src  string
		want string
	}{
		"target is not external": {
			src: minimal + `
  - id: touchflows-connect
    environment: production
    routes:
      - from: ingest
        handlers:
          talkwalker.messages: talkwalker
    database:
      dsn_env: GOHORIZON_TOUCHFLOWS_DSN
    pipelines:
      - name: talkwalker
        handlers: [talkwalker.messages]
        table: messages
`,
			want: "must set external: true",
		},
		"target does not list the handler": {
			src:  minimal + routedApp("talkwalker", "talkwalker.senders"),
			want: `does not list handler "talkwalker.messages"`,
		},
		"target is not configured": {
			src:  minimal + routedApp("nowhere", "talkwalker.messages"),
			want: `target "nowhere" is not a configured pipeline`,
		},
		"handler also runs here": {
			src: minimal + `
  - id: touchflows-connect
    environment: production
    routes:
      - from: ingest
        handlers:
          talkwalker.messages: talkwalker
    database:
      dsn_env: GOHORIZON_TOUCHFLOWS_DSN
    pipelines:
      - name: local
        handlers: [talkwalker.messages]
        table: messages
      - name: talkwalker
        external: true
        handlers: [talkwalker.messages]
`,
			want: "a handler is either local or routed",
		},
		"source is also a pipeline": {
			src: minimal + `
  - id: touchflows-connect
    environment: production
    routes:
      - from: talkwalker
        handlers:
          talkwalker.messages: talkwalker
    pipelines:
      - name: talkwalker
        external: true
        handlers: [talkwalker.messages]
`,
			want: "a route source is read only by the router",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := parseValidate(t, tc.src)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate = %v, want an error mentioning %q", err, tc.want)
			}
		})
	}
}

func TestAnExternalPipelineNeedsNoDatabase(t *testing.T) {
	if _, err := parseValidate(t, minimal+routedApp("talkwalker", "talkwalker.messages")); err != nil {
		t.Fatalf("an application whose only pipeline is external was refused a database: %v", err)
	}
}

func TestRouteTunablesAreRead(t *testing.T) {
	src := minimal + `
  - id: touchflows-connect
    environment: production
    routes:
      - from: ingest
        batch: 16
        block_seconds: 1
        claim_idle_seconds: 45
        shutdown_grace_seconds: 8
        handlers:
          talkwalker.messages: talkwalker
    pipelines:
      - name: talkwalker
        external: true
        handlers: [talkwalker.messages]
`
	cfg, err := parseValidate(t, src)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	var app *Application
	for i := range cfg.Applications {
		if cfg.Applications[i].ID == "touchflows-connect" {
			app = &cfg.Applications[i]
		}
	}
	if app == nil || len(app.Routes) != 1 {
		t.Fatalf("routes = %+v, want one route block", app)
	}
	route := app.Routes[0]
	if route.Batch != 16 || route.BlockSeconds != 1 || route.ClaimIdleSeconds != 45 || route.ShutdownGraceSeconds != 8 {
		t.Errorf("route tunables = %+v, want the configured batch, block, claim idle and shutdown grace", route)
	}
}

func TestRouteTunablesAreBounded(t *testing.T) {
	cases := map[string]struct {
		setters string
		want    string
	}{
		"batch too large":         {"        batch: 1001\n", "batch: must be between 0 and 1000"},
		"negative block":          {"        block_seconds: -1\n", "block_seconds: must be between 0 and 60"},
		"block too large":         {"        block_seconds: 61\n", "block_seconds: must be between 0 and 60"},
		"negative claim idle":     {"        claim_idle_seconds: -1\n", "claim_idle_seconds: must be between 0 and 86400"},
		"claim idle past a day":   {"        claim_idle_seconds: 86401\n", "claim_idle_seconds: must be between 0 and 86400"},
		"negative shutdown grace": {"        shutdown_grace_seconds: -1\n", "shutdown_grace_seconds: must be between 0 and 300"},
		"shutdown grace too long": {"        shutdown_grace_seconds: 301\n", "shutdown_grace_seconds: must be between 0 and 300"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			src := minimal + `
  - id: touchflows-connect
    environment: production
    routes:
      - from: ingest
` + tc.setters + `        handlers:
          talkwalker.messages: talkwalker
    pipelines:
      - name: talkwalker
        external: true
        handlers: [talkwalker.messages]
`
			_, err := parseValidate(t, src)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Validate = %v, want an error mentioning %q", err, tc.want)
			}
		})
	}
}
