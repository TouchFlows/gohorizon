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
