// Package api exposes the read-only operational endpoints: health, queue and job history,
// and the Prometheus scrape of the same state.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/gohorizon/gohorizon/internal/adapter"
	"github.com/gohorizon/gohorizon/internal/audit"
	"github.com/gohorizon/gohorizon/internal/auth"
	"github.com/gohorizon/gohorizon/internal/health"
	"github.com/gohorizon/gohorizon/internal/jobs"
	"github.com/gohorizon/gohorizon/internal/metrics"
)

// Provider is everything the endpoints expose: the current report, the persisted per-queue
// history and job history, and the actions the API takes on the pool and on its failed jobs.
type Provider interface {
	Report() health.Report
	// Capabilities is what the application said about itself at startup, and why it could not
	// answer when it did not. It is published read-only so a client can gate what it offers
	// (docs/adr/0014).
	Capabilities() (adapter.Capabilities, error)
	// CapabilityRead is the descriptor together with the facts the document publishes about its
	// own read — when it was taken, when the deployment went read-only, what it contradicts —
	// taken in one read, so a response cannot pair an answer with another read's dates
	// (docs/adr/0014).
	CapabilityRead() health.CapabilityRead
	// ReprobeCapabilities re-reads the descriptor now, publishes the answer and returns the read
	// it published, so a repair can be confirmed without waiting out the interval or restarting
	// the service — and the confirmation is the same read as the document answering with it
	// (docs/adr/0014).
	ReprobeCapabilities(ctx context.Context) health.CapabilityRead
	Buckets(ctx context.Context, resolution metrics.Resolution, queue string, from, to time.Time) ([]metrics.Bucket, error)
	Jobs(ctx context.Context, query metrics.JobQuery) ([]metrics.Job, error)
	Job(ctx context.Context, jobID string) (metrics.Job, error)
	// FailedJobs lists the application's own failed store through the adapter, which is the
	// same store retry and delete act on (docs/adr/0013).
	FailedJobs(ctx context.Context, query adapter.FailedJobQuery) (adapter.FailedJobsPage, error)
	// RestartWorker asks the supervisor that runs uuid to stop the worker gracefully and
	// start its replacement in the same slot (docs/adr/0011).
	RestartWorker(uuid string) error
	// RetryFailedJob asks the application to push one failed job back onto its queue through
	// its own `queue:retry` command (docs/adr/0012).
	RetryFailedJob(ctx context.Context, id string) error
	// ForgetFailedJob asks the application to delete one failed job through its own
	// `queue:forget` command (docs/adr/0012).
	ForgetFailedJob(ctx context.Context, id string) error
	// NativePipelines names the native job pipelines this service runs, each with its application.
	// The native dead-letter actions are offered when there is at least one (docs/adr/0017).
	NativePipelines() []jobs.NativePipeline
	// RequeueDeadJob moves one dead-lettered entry of a native pipeline in an application back to its
	// job stream and returns the new entry's id (docs/adr/0017).
	RequeueDeadJob(ctx context.Context, application, pipeline, id string) (requeued, sourceID string, err error)
	// PurgeDeadJob removes one dead-lettered entry of a native pipeline in an application (docs/adr/0017).
	PurgeDeadJob(ctx context.Context, application, pipeline, id string) error
	// ListDeadJobs reads one page of a native pipeline's dead-letter stream in an application, newest
	// first, after the entry before names when it is set (docs/adr/0017).
	ListDeadJobs(ctx context.Context, application, pipeline, before string, limit int) (jobs.DeadJobsPage, error)
}

// defaultHistoryWindows is the range the metrics endpoint answers when no `from` is
// given, per resolution: an hour, a day or a month.
var defaultHistoryWindows = map[metrics.Resolution]time.Duration{
	metrics.ResolutionMinute: time.Hour,
	metrics.ResolutionHourly: 24 * time.Hour,
	metrics.ResolutionDaily:  30 * 24 * time.Hour,
}

// Option configures the router without changing the shape every existing caller uses.
type Option func(*routerOptions)

type routerOptions struct {
	// auth is nil when the deployment has no users, which leaves the API open as it was
	// before Milestone 3.
	auth *auth.Store
}

// WithAuth requires a signed-in session for every operational endpoint except the
// session routes themselves and the Prometheus scrape.
func WithAuth(store *auth.Store) Option {
	return func(o *routerOptions) { o.auth = store }
}

func NewRouter(provider Provider, log *slog.Logger, opts ...Option) http.Handler {
	var options routerOptions
	for _, opt := range opts {
		opt(&options)
	}

	r := chi.NewRouter()
	r.Use(recoverer(log))

	// One record per session action. It is written through the same logger the service
	// already runs, so it ships and rotates with everything else (docs/adr/0010).
	auditor := audit.New(log)
	// One gate for the process: two presses must share it, or each would decide it is the only
	// read (docs/adr/0014).
	refreshGate := newCapabilityRefreshGate()

	// The scrape path is the conventional one, outside the versioned API: a Prometheus
	// configuration names it, not a client written against this service.
	r.Get("/metrics", metricsExposition(provider))

	r.Route("/api/v1", func(r chi.Router) {
		if store := options.auth; store != nil {
			// The session routes are the way in, so they answer without one. Everything
			// else that reports operational state sits behind the gate below.
			r.Post("/session", signIn(store, log, auditor))
			r.Get("/session", currentSession(store, auditor))
			r.Delete("/session", signOut(store, auditor))
		} else {
			// The dashboard asks who it is talking to before it draws a page, and an open
			// service has nobody to be. Answering in JSON says that plainly, so the bundle
			// can tell "authentication is off" from "you are not signed in" — the shell
			// would answer a missing route, and a page cannot read that as an answer.
			r.Get("/session", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Cache-Control", "no-store")
				writeError(w, http.StatusNotFound, "authentication is not configured")
			})
		}

		// Administration is the only part of this API that changes the world, so it carries
		// the controls the reads do not need: a role below the minimum is refused, the
		// mutation must echo the token from the cookie (docs/adr/0011), and an action the
		// descriptor does not offer is refused before it can run (docs/adr/0014).
		//
		// It is mounted only when the deployment has users. With nobody to hold a role there
		// is nobody to allow, and inventing an anonymous administrator is exactly what the
		// roles exist to avoid, so an open service simply has no administrative route.
		if store := options.auth; store != nil {
			r.Group(func(r chi.Router) {
				r.Use(requireSession(store, auditor))
				// Each route names the action its refusals are recorded under, so a token missing
				// from a retry is never filed as a restart (docs/adr/0010).
				r.With(
					requireRole(store, auth.RoleOperator, audit.ActionWorkerRestart, auditor),
					requireCSRF(store, audit.ActionWorkerRestart, auditor),
					requireCapability(provider, "restart_workers", audit.ActionWorkerRestart, store, auditor),
				).Post("/workers/{worker}/restart", restartWorker(provider, store, log, auditor))
				r.With(
					requireRole(store, auth.RoleOperator, audit.ActionFailedJobRetry, auditor),
					requireCSRF(store, audit.ActionFailedJobRetry, auditor),
					requireCapability(provider, "failed_job_retry", audit.ActionFailedJobRetry, store, auditor),
				).Post("/failed/{job}/retry", retryFailedJob(provider, store, log, auditor))
				r.With(
					requireRole(store, auth.RoleOperator, audit.ActionFailedJobDelete, auditor),
					requireCSRF(store, audit.ActionFailedJobDelete, auditor),
					requireCapability(provider, "failed_job_delete", audit.ActionFailedJobDelete, store, auditor),
				).Delete("/failed/{job}", deleteFailedJob(provider, store, log, auditor))
				// Reading the dead-letter stream is open to every signed-in role: it shows what failed and why,
				// never the payload the requeue would run again (docs/adr/0017).
				r.With(requireReadCapability(provider, "native_job_list")).Get("/native/{application}/{pipeline}/dead", listDeadJobs(provider, log))
				r.With(
					requireRole(store, auth.RoleOperator, audit.ActionNativeJobRequeue, auditor),
					requireCSRF(store, audit.ActionNativeJobRequeue, auditor),
					requireCapability(provider, "native_job_requeue", audit.ActionNativeJobRequeue, store, auditor),
				).Post("/native/{application}/{pipeline}/dead/{job}/requeue", requeueDeadJob(provider, store, log, auditor))
				r.With(
					requireRole(store, auth.RoleOperator, audit.ActionNativeJobPurge, auditor),
					requireCSRF(store, audit.ActionNativeJobPurge, auditor),
					requireCapability(provider, "native_job_purge", audit.ActionNativeJobPurge, store, auditor),
				).Delete("/native/{application}/{pipeline}/dead/{job}", purgeDeadJob(provider, store, log, auditor))
				// Re-reading the descriptor is what someone asks for right after repairing a
				// deployment. It answers with the document a GET would, and it is deliberately not
				// gated on the descriptor: the deployment presented as read-only is exactly the one
				// worth re-reading (docs/adr/0014).
				r.With(
					requireRole(store, auth.RoleAdministrator, audit.ActionCapabilityRefresh, auditor),
					requireCSRF(store, audit.ActionCapabilityRefresh, auditor),
				).Post("/capabilities/refresh", refreshCapabilities(provider, store, auditor, refreshGate))
			})
		}

		r.Group(func(r chi.Router) {
			if store := options.auth; store != nil {
				r.Use(requireSession(store, auditor))
			}
			r.Get("/health", func(w http.ResponseWriter, _ *http.Request) {
				report := provider.Report()
				// Only a lost ownership lock answers 503. A degraded status from a broken unit is
				// reported in the body, so a probe that reads the code alone keeps the instance in service.
				status := http.StatusOK
				if report.Status != "ok" && !report.Lock.Held {
					status = http.StatusServiceUnavailable
				}
				writeJSON(w, status, report)
			})
			// The reads follow the facts the application reports about itself, the same ones the
			// descriptor withholds operations for: a deployment with no telemetry stream has no
			// history to page through, and a failed-list payload this service cannot read is not
			// one to serve. The refusal is the descriptor's own reason, so a monitor that never
			// asks it is told why instead of being handed an empty page (docs/adr/0014).
			r.With(requireReadCapability(provider, "telemetry")).Get("/metrics", metricsHistory(provider, log))
			r.With(requireReadCapability(provider, "telemetry")).Get("/jobs", jobHistory(provider, log))
			r.With(requireReadCapability(provider, "telemetry")).Get("/jobs/{id}", jobDetail(provider, log))
			// The failed store is read through the application, not from the history above,
			// so the list and the two actions always name the same records.
			r.With(requireReadCapability(provider, "failed_jobs_list")).Get("/failed", failedJobList(provider, log))
			// What the application supports, read-only and unprivileged: it decides which
			// controls a client may draw, so every signed-in role has to be able to ask
			// (docs/adr/0014).
			r.Get("/capabilities", capabilities(provider))
		})
	})

	// Everything the versioned API does not claim is the dashboard: a bundle asset, or the
	// shell for a client route (docs/adr/0008).
	r.NotFound(dashboard())

	return r
}

// metricsResponse carries the store's buckets unchanged; their JSON tags are the wire
// shape, so there is no second copy of the same fields to keep in step.
type metricsResponse struct {
	Queue      string             `json:"queue"`
	Resolution metrics.Resolution `json:"resolution"`
	From       time.Time          `json:"from"`
	To         time.Time          `json:"to"`
	Buckets    []metrics.Bucket   `json:"buckets"`
}

// metricsHistory reads one queue's persisted history for [from, to) at the requested
// resolution (minute when omitted) from the existing store. It is read-only; the
// dashboard consumes it later (docs/adr/0007).
func metricsHistory(provider Provider, log *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()

		queue := strings.TrimSpace(query.Get("queue"))
		if queue == "" {
			writeError(w, http.StatusBadRequest, "queue is required")
			return
		}

		resolution := metrics.ResolutionMinute
		if raw := strings.TrimSpace(query.Get("resolution")); raw != "" {
			switch candidate := metrics.Resolution(raw); candidate {
			case metrics.ResolutionMinute, metrics.ResolutionHourly, metrics.ResolutionDaily:
				resolution = candidate
			default:
				writeError(w, http.StatusBadRequest, "resolution must be minute, hourly or daily")
				return
			}
		}

		to := time.Now().UTC()
		if raw := query.Get("to"); raw != "" {
			parsed, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				writeError(w, http.StatusBadRequest, "to must be an RFC 3339 timestamp")
				return
			}
			to = parsed.UTC()
		}

		from := to.Add(-defaultHistoryWindows[resolution])
		if raw := query.Get("from"); raw != "" {
			parsed, err := time.Parse(time.RFC3339, raw)
			if err != nil {
				writeError(w, http.StatusBadRequest, "from must be an RFC 3339 timestamp")
				return
			}
			from = parsed.UTC()
		}
		if !from.Before(to) {
			writeError(w, http.StatusBadRequest, "from must be before to")
			return
		}

		buckets, err := provider.Buckets(r.Context(), resolution, queue, from, to)
		if err != nil {
			if errors.Is(err, metrics.ErrDisabled) {
				writeError(w, http.StatusServiceUnavailable, err.Error())
				return
			}
			// The store's error may name the database path; keep it out of the response.
			log.Error("read metrics history", "queue", queue, "error", err)
			writeError(w, http.StatusInternalServerError, "could not read metrics history")
			return
		}

		if buckets == nil {
			buckets = []metrics.Bucket{} // an empty range is [], never null
		}
		writeJSON(w, http.StatusOK, metricsResponse{Queue: queue, Resolution: resolution, From: from, To: to, Buckets: buckets})
	}
}

// tokenLabel names a machine token as an audit line names it: the token name and id.
func tokenLabel(name, id string) string {
	return "token " + name + " (" + id + ")"
}

// recordBearerRefusal writes the audit line for a bearer credential that did not authenticate.
// The reason goes to the log only; the client answer stays the same.
func recordBearerRefusal(r *http.Request, store *auth.Store, auditor *audit.Logger, result auth.BearerResult) {
	user := ""
	if result.Token.ID != "" {
		user = tokenLabel(result.Token.Name, result.Token.ID)
	}
	auditor.Record(r, audit.Event{
		Action:  audit.ActionTokenRequest,
		Outcome: audit.OutcomeRefused,
		User:    user,
		Address: store.ClientAddress(r),
		Detail:  result.Reason,
	})
}

// recordTokenRead records a read that a machine token authenticated: token identity, method and
// path (added by the logger), and the target (docs/adr/0018). The actor is the asserted user when
// the request carries a valid assertion, with the token in the detail; a token acting alone is
// named by its token label. Session-cookie reads are not recorded, because the contract covers
// machine tokens and the dashboard polls reads continuously.
func recordTokenRead(r *http.Request, store *auth.Store, auditor *audit.Logger, identity auth.Identity) {
	auditor.Record(r, audit.Event{
		Action:  audit.ActionTokenRequest,
		Outcome: audit.OutcomeAllowed,
		User:    identity.Name,
		Role:    identity.Role,
		Address: store.ClientAddress(r),
		Detail:  withVia("", identity),
	})
}

// requireSession refuses anything but a valid session or machine token. The answer is JSON like the
// rest of the API, so a client can tell an unauthenticated call from an unavailable one. A refused
// bearer credential is recorded with its reason, and a token-authenticated read is recorded as
// token-request (docs/adr/0018, docs/adr/0020).
func requireSession(store *auth.Store, auditor *audit.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			result := store.Bearer(r)
			if result.Presented {
				if !result.OK {
					recordBearerRefusal(r, store, auditor, result)
					w.Header().Set("Cache-Control", "no-store")
					writeError(w, http.StatusUnauthorized, "authentication required")
					return
				}
				if r.Method == http.MethodGet || r.Method == http.MethodHead {
					recordTokenRead(r, store, auditor, result.Identity)
				}
			} else if _, ok := store.Current(r); !ok {
				w.Header().Set("Cache-Control", "no-store")
				writeError(w, http.StatusUnauthorized, "authentication required")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// requireRole refuses a session whose role is below minimum. The refusal is recorded, because
// "why could this person not do it" is one of the questions an audit trail exists to answer,
// and a role that silently did nothing is indistinguishable from a bug.
func requireRole(store *auth.Store, minimum, action string, auditor *audit.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			identity, ok := store.Current(r)
			if !ok {
				// The session check ran first; one that ended between the two is refused
				// exactly like one that was never there.
				w.Header().Set("Cache-Control", "no-store")
				writeError(w, http.StatusUnauthorized, "authentication required")
				return
			}
			// A machine token's own permission is checked first, exactly as a session's role is.
			// An operator token may then act only for a person: it presents a verified assertion,
			// which is consumed here, once, and the action is checked against the named user's role
			// (docs/adr/0020). A viewer named in an assertion is refused even with an operator token.
			if auth.Rank(identity.Role) < auth.Rank(minimum) {
				refuseRole(w, r, store, action, minimum, identity, auditor)
				return
			}
			if identity.Machine && auth.Rank(minimum) > auth.Rank(auth.RoleViewer) {
				delegated, err := store.Operate(r)
				if err != nil {
					refuseMachineAction(w, r, store, action, identity, auditor, err)
					return
				}
				identity = delegated
				if auth.Rank(identity.Role) < auth.Rank(minimum) {
					refuseRole(w, r, store, action, minimum, identity, auditor)
					return
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}

// refuseRole answers a caller whose role is below the minimum, and records the refusal.
func refuseRole(w http.ResponseWriter, r *http.Request, store *auth.Store, action, minimum string, identity auth.Identity, auditor *audit.Logger) {
	auditor.Record(r, audit.Event{
		Action:  action,
		Outcome: audit.OutcomeRefused,
		User:    identity.Name,
		Role:    identity.Role,
		Address: store.ClientAddress(r),
		Detail:  withVia(minimum+" role required", identity),
	})
	w.Header().Set("Cache-Control", "no-store")
	writeError(w, http.StatusForbidden, minimum+" role required")
}

// refuseMachineAction answers an operator action a machine token could not make for a person, and
// records why. The client learns only that a delegated request was refused, so a token holder cannot
// tell which users exist, except when no assertion was presented at all: that keeps the wording a
// token has always been refused with.
func refuseMachineAction(w http.ResponseWriter, r *http.Request, store *auth.Store, action string, identity auth.Identity, auditor *audit.Logger, err error) {
	var assertionErr *auth.AssertionError
	switch {
	case errors.Is(err, auth.ErrNoAssertion):
		auditor.Record(r, audit.Event{
			Action:  action,
			Outcome: audit.OutcomeRefused,
			User:    identity.Name,
			Role:    identity.Role,
			Address: store.ClientAddress(r),
			Detail:  withVia(err.Error(), identity),
		})
		w.Header().Set("Cache-Control", "no-store")
		writeError(w, http.StatusForbidden, err.Error())
	case errors.As(err, &assertionErr):
		auditor.Record(r, audit.Event{
			Action:  action,
			Outcome: audit.OutcomeRefused,
			User:    identity.Name,
			Role:    identity.Role,
			Address: store.ClientAddress(r),
			Detail:  withVia(assertionErr.Reason, identity),
		})
		w.Header().Set("Cache-Control", "no-store")
		writeError(w, http.StatusForbidden, "delegated request refused")
	case errors.Is(err, auth.ErrTokenRefused):
		auditor.Record(r, audit.Event{
			Action:  action,
			Outcome: audit.OutcomeRefused,
			User:    identity.Name,
			Role:    identity.Role,
			Address: store.ClientAddress(r),
			Detail:  withVia("machine token refused", identity),
		})
		w.Header().Set("Cache-Control", "no-store")
		writeError(w, http.StatusUnauthorized, "authentication required")
	default:
		auditor.Record(r, audit.Event{
			Action:  action,
			Outcome: audit.OutcomeRefused,
			User:    identity.Name,
			Role:    identity.Role,
			Address: store.ClientAddress(r),
			Detail:  withVia("could not check the delegated request: "+err.Error(), identity),
		})
		w.Header().Set("Cache-Control", "no-store")
		writeError(w, http.StatusInternalServerError, "could not check the delegated request")
	}
}

// withVia adds the token a delegated request acts through to an audit detail, so one line carries
// both the token and the action's target (docs/adr/0020).
func withVia(detail string, identity auth.Identity) string {
	if identity.Via == "" {
		return detail
	}
	if detail == "" {
		return "delegated by " + identity.Via
	}
	return detail + "; delegated by " + identity.Via
}

// requireCSRF demands the double-submit token: a header repeating the cookie's value. The
// session cookie is SameSite=Lax, which already keeps another site's form post from carrying
// it; the token covers what that does not — a client replaying a captured request, a browser
// that does not implement the attribute — and it costs no server state. Neither half is
// secret: what it proves is that the request came from a page on this origin, since only that
// page can read the cookie and set the header (docs/adr/0011).
func requireCSRF(store *auth.Store, action string, auditor *audit.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// A machine token travels in a header that a browser does not send on its own, so no
			// cross-site form can ride on it and the double-submit check has nothing to protect.
			if identity, ok := store.Current(r); ok && identity.Machine {
				next.ServeHTTP(w, r)
				return
			}
			if store.VerifyCSRF(r) {
				next.ServeHTTP(w, r)
				return
			}
			identity, _ := store.Current(r)
			auditor.Record(r, audit.Event{
				Action:  action,
				Outcome: audit.OutcomeRefused,
				User:    identity.Name,
				Role:    identity.Role,
				Address: store.ClientAddress(r),
				Detail:  "CSRF token missing or mismatched",
			})
			w.Header().Set("Cache-Control", "no-store")
			writeError(w, http.StatusForbidden, "CSRF token missing or mismatched")
		})
	}
}

// requireReadCapability refuses a read whose operation the application's own answer withholds —
// no telemetry stream, so there is no history to page through; a failed-list payload this service
// does not read — with the reason the descriptor publishes for it. A caller that never asks the
// descriptor is told the deployment cannot fill the page rather than served an empty one.
//
// It follows the reported facts rather than the whole-descriptor state on purpose: a descriptor
// that could not be read says nothing about the other commands, which may still answer, so a
// deployment missing only its capabilities command keeps its history and its failed list
// (docs/adr/0014). Nothing is recorded: a read repeats on every poll, and an audit line per poll
// would describe a page rather than somebody's action.
func requireReadCapability(provider Provider, operation string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if reason := reportedRefusal(provider, operation); reason != "" {
				w.Header().Set("Cache-Control", "no-store")
				writeError(w, http.StatusServiceUnavailable, reason)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// reportedRefusal is why the application's answer withholds operation, or "" when it offers it —
// or when the descriptor could not be read at all, which is not a report about this command.
func reportedRefusal(provider Provider, operation string) string {
	caps, err := provider.Capabilities()
	if err != nil || !caps.Supported() {
		return ""
	}
	// The same derivation the descriptor publishes, so a caller refused here reads exactly what
	// the dashboard would have said about the missing screen.
	operations, reasons := capabilityOperations(caps, true, "", len(provider.NativePipelines()) > 0)
	if operations[operation] {
		return ""
	}
	return reasons[operation]
}

// requireCapability refuses an action the published descriptor does not offer, with the
// descriptor's own reason. The dashboard already drops these controls, so this is the same
// answer for a caller that kept them: a deployment that cannot describe itself is presented as
// read-only, restart included, and an action that would run a command this service cannot
// vouch for is not one it takes (docs/adr/0014). It runs last, so a caller refused for its
// role or its token is told that instead of being told the deployment is read-only.
func requireCapability(provider Provider, operation, action string, store *auth.Store, auditor *audit.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			caps, err := provider.Capabilities()
			available := err == nil && caps.Supported()
			unavailable := ""
			if !available {
				unavailable = caps.Reason(err)
			}
			// The same derivation the descriptor publishes, so a caller refused here is told
			// exactly what the dashboard would have said about the missing control.
			operations, reasons := capabilityOperations(caps, available, unavailable, len(provider.NativePipelines()) > 0)
			if operations[operation] {
				next.ServeHTTP(w, r)
				return
			}

			reason := reasons[operation]
			if reason == "" {
				reason = unavailable
			}
			me, _ := store.Current(r)
			auditor.Record(r, audit.Event{
				Action:  action,
				Outcome: audit.OutcomeRefused,
				User:    me.Name,
				Role:    me.Role,
				Address: store.ClientAddress(r),
				Detail:  withVia(reason, me),
			})
			w.Header().Set("Cache-Control", "no-store")
			writeError(w, http.StatusServiceUnavailable, reason)
		})
	}
}

// restartWorker restarts one worker: the supervisor stops it gracefully and starts its
// replacement in the same slot, so the job in flight finishes instead of being killed
// (docs/adr/0002). The id is looked up in the snapshot before anything is done with it, so a
// worker nobody runs is a 404 rather than an entry point into the pool: the API takes an id
// from the report it just served, never a command or a path (handoff §13).
func restartWorker(provider Provider, store *auth.Store, log *slog.Logger, auditor *audit.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		uuid := chi.URLParam(r, "worker")
		identity, _ := store.Current(r)
		refuse := func(status int, detail, message string) {
			auditor.Record(r, audit.Event{
				Action:  audit.ActionWorkerRestart,
				Outcome: audit.OutcomeRefused,
				User:    identity.Name,
				Role:    identity.Role,
				Address: store.ClientAddress(r),
				Detail:  withVia(detail, identity),
			})
			w.Header().Set("Cache-Control", "no-store")
			writeError(w, status, message)
		}

		supervisorID, found := supervisorOf(provider.Report(), uuid)
		if !found {
			refuse(http.StatusNotFound, "no worker with id "+uuid, "worker not found")
			return
		}
		if err := provider.RestartWorker(uuid); err != nil {
			// The snapshot had it a moment ago, so it exited in between. The request was
			// well formed; there is simply nothing left to restart.
			log.Warn("restart worker", "worker", uuid, "error", err)
			refuse(http.StatusConflict, "no longer running: "+err.Error(), "the worker is no longer running")
			return
		}

		auditor.Record(r, audit.Event{
			Action:  audit.ActionWorkerRestart,
			Outcome: audit.OutcomeAllowed,
			User:    identity.Name,
			Role:    identity.Role,
			Address: store.ClientAddress(r),
			Detail:  withVia("supervisor "+supervisorID, identity),
		})
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusAccepted, map[string]string{"worker": uuid, "supervisor": supervisorID})
	}
}

// failedJobIdentity is the id a failed record is named by in the path. The application's own
// failed store decides whether that record exists, so this only keeps the value one,
// non-option argument on the command line: nothing a caller sends can become an artisan option
// (docs/adr/0012).
func failedJobIdentity(w http.ResponseWriter, r *http.Request) (string, bool) {
	identity := strings.TrimSpace(chi.URLParam(r, "job"))
	if identity == "" || strings.HasPrefix(identity, "-") || strings.ContainsAny(identity, "\x00\r\n\t") {
		writeError(w, http.StatusBadRequest, "job must be the id of one failed job")
		return "", false
	}
	return identity, true
}

// failedJobQueue names the queue history recorded for identity, and is empty when history is
// disabled or no longer holds that attempt. It is detail for the answer and the audit record,
// never a gate: history is pruned, so a failed record older than its window is still
// actionable, and a deployment without history still retries and deletes (docs/adr/0012,
// docs/adr/0013).
func failedJobQueue(ctx context.Context, provider Provider, identity string) string {
	job, err := provider.Job(ctx, identity)
	if err != nil {
		return ""
	}
	return job.Queue
}

// failedJobCommandError maps a refused or failed application command onto its answer, so retry
// and delete report the same thing in the same words. The application is the only place that
// knows whether it still stores the job.
func failedJobCommandError(w http.ResponseWriter, r *http.Request, store *auth.Store, log *slog.Logger, auditor *audit.Logger, action string, identity string, verb string, err error) {
	if errors.Is(err, adapter.ErrFailedJobNotFound) {
		// The store is the answer: it has no record with that id, whether it was never stored
		// or has already been retried or forgotten.
		refuseFailedJobAction(w, r, store, auditor, action, http.StatusNotFound,
			"the application no longer stores "+identity, "failed job not found")
		return
	}
	log.Warn("failed job "+verb, "job", identity, "error", err)
	message := "the application could not " + verb + " the job"
	refuseFailedJobAction(w, r, store, auditor, action, http.StatusServiceUnavailable, message, message)
}

// refuseFailedJobAction records a refused failed-job action and answers with its reason, so
// every path in this group leaves one shape of record (docs/adr/0010).
func refuseFailedJobAction(w http.ResponseWriter, r *http.Request, store *auth.Store, auditor *audit.Logger, action string, status int, detail, message string) {
	me, _ := store.Current(r)
	auditor.Record(r, audit.Event{
		Action:  action,
		Outcome: audit.OutcomeRefused,
		User:    me.Name,
		Role:    me.Role,
		Address: store.ClientAddress(r),
		Detail:  withVia(detail, me),
	})
	w.Header().Set("Cache-Control", "no-store")
	writeError(w, status, message)
}

// allowFailedJobAction records an action that happened, naming the queue the job belongs to so
// the record says where the work landed rather than only which id was touched — and saying the
// queue is unknown when history could not supply it, rather than leaving the detail blank.
func allowFailedJobAction(w http.ResponseWriter, r *http.Request, store *auth.Store, auditor *audit.Logger, action string, queue string) {
	me, _ := store.Current(r)
	detail := "queue " + queue
	if queue == "" {
		// History could not name the queue (pruned, or disabled), which does not make the
		// action any less done: say so rather than leaving the record with a bare "queue ".
		detail = "queue unknown"
	}
	auditor.Record(r, audit.Event{
		Action:  action,
		Outcome: audit.OutcomeAllowed,
		User:    me.Name,
		Role:    me.Role,
		Address: store.ClientAddress(r),
		Detail:  withVia(detail, me),
	})
	w.Header().Set("Cache-Control", "no-store")
}

// retryFailedJob pushes one failed job back onto its queue through the application's own
// `queue:retry`, so GoHorizon still writes no queue key (handoff §13, docs/adr/0012). The work
// is queued rather than done, which is why the answer is 202.
func retryFailedJob(provider Provider, store *auth.Store, log *slog.Logger, auditor *audit.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		identity, ok := failedJobIdentity(w, r)
		if !ok {
			return
		}
		queue := failedJobQueue(r.Context(), provider, identity)

		if err := provider.RetryFailedJob(r.Context(), identity); err != nil {
			failedJobCommandError(w, r, store, log, auditor, audit.ActionFailedJobRetry, identity, "retry", err)
			return
		}

		allowFailedJobAction(w, r, store, auditor, audit.ActionFailedJobRetry, queue)
		writeJSON(w, http.StatusAccepted, map[string]string{"job": identity, "queue": queue})
	}
}

// deleteFailedJob removes one failed job through the application's own `queue:forget`
// (docs/adr/0012). The record is gone when the application answers, so this is a 200 rather
// than the 202 a retry gets: there is no queued work left to wait for.
func deleteFailedJob(provider Provider, store *auth.Store, log *slog.Logger, auditor *audit.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		identity, ok := failedJobIdentity(w, r)
		if !ok {
			return
		}
		queue := failedJobQueue(r.Context(), provider, identity)

		if err := provider.ForgetFailedJob(r.Context(), identity); err != nil {
			failedJobCommandError(w, r, store, log, auditor, audit.ActionFailedJobDelete, identity, "delete", err)
			return
		}

		allowFailedJobAction(w, r, store, auditor, audit.ActionFailedJobDelete, queue)
		writeJSON(w, http.StatusOK, map[string]string{"job": identity, "queue": queue})
	}
}

// supervisorOf names the supervisor running a worker, so the answer and the record can say
// which pool the action landed in.
func supervisorOf(report health.Report, uuid string) (string, bool) {
	for _, supervisor := range report.Supervisors {
		for _, worker := range supervisor.Workers {
			if worker.UUID == uuid {
				return supervisor.ID, true
			}
		}
	}
	return "", false
}

// signIn exchanges a name and password for a session cookie. An unknown name and a wrong
// password get the same answer, and a caller that keeps failing waits out the limiter.
func signIn(store *auth.Store, log *slog.Logger, auditor *audit.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// A bad bearer credential is refused the same way GET /api/v1/session refuses it,
		// before the password is read or counted against the sign-in limiter.
		if result := store.Bearer(r); result.Presented && !result.OK {
			recordBearerRefusal(r, store, auditor, result)
			w.Header().Set("Cache-Control", "no-store")
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		var body struct {
			Name     string `json:"name"`
			Password string `json:"password"`
		}
		// A sign-in body is tiny; a larger one is a client mistake, not a credential.
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "name and password are required")
			return
		}

		identity, err := store.Authenticate(r, body.Name, body.Password)
		if err != nil {
			address := store.ClientAddress(r)
			var limited *auth.RateLimitedError
			if errors.As(err, &limited) {
				// The limiter answered before the password was checked, so the record says it
				// was held back rather than refused: those are different questions.
				auditor.Record(r, audit.Event{
					Action:  audit.ActionSignIn,
					Outcome: audit.OutcomeLimited,
					User:    body.Name,
					Address: address,
					Detail:  "too many attempts from this address",
				})
				seconds := int(math.Ceil(limited.RetryAfter.Seconds()))
				w.Header().Set("Retry-After", strconv.Itoa(seconds))
				writeError(w, http.StatusTooManyRequests, "too many sign-in attempts; try again later")
				return
			}
			auditor.Record(r, audit.Event{
				Action:  audit.ActionSignIn,
				Outcome: audit.OutcomeRefused,
				User:    body.Name,
				Address: address,
				Detail:  "invalid credentials",
			})
			log.Warn("sign-in refused", "user", body.Name, "address", address)
			writeError(w, http.StatusUnauthorized, "invalid credentials")
			return
		}

		// The body and the cookie both name a session, so neither may be cached by a proxy.
		w.Header().Set("Cache-Control", "no-store")
		// The record is written before the cookie, so a session that exists in a browser
		// always has a line that says it was started, and by whom.
		auditor.Record(r, audit.Event{
			Action:  audit.ActionSignIn,
			Outcome: audit.OutcomeAllowed,
			User:    identity.Name,
			Role:    identity.Role,
			Address: store.ClientAddress(r),
		})
		if err := store.Start(w, r, identity); err != nil {
			// The store no longer answers the request itself, so this is the only status
			// line written: a session the server could not sign is a failed sign-in.
			log.Error("start session", "user", identity.Name, "error", err)
			writeError(w, http.StatusInternalServerError, "could not start a session")
			return
		}
		// The token a mutation has to echo is issued with the session, so a browser never has
		// to ask for it separately before its first administrative call.
		store.IssueCSRF(w, r)
		writeJSON(w, http.StatusOK, identity)
	}
}

// currentSession answers who the caller is, and is how the dashboard decides between the
// sign-in screen and the pages.
func currentSession(store *auth.Store, auditor *audit.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var identity auth.Identity
		result := store.Bearer(r)
		if result.Presented {
			if !result.OK {
				recordBearerRefusal(r, store, auditor, result)
				writeError(w, http.StatusUnauthorized, "authentication required")
				return
			}
			recordTokenRead(r, store, auditor, result.Identity)
			identity = result.Identity
		} else {
			var ok bool
			identity, ok = store.Current(r)
			if !ok {
				writeError(w, http.StatusUnauthorized, "authentication required")
				return
			}
		}
		// A session started before mutations existed has no token; reading the session is
		// where the bundle learns who it is, so this is where it picks one up.
		if _, err := r.Cookie(auth.CSRFCookie); err != nil {
			store.IssueCSRF(w, r)
		}
		writeJSON(w, http.StatusOK, identity)
	}
}

// recordSignOut writes the sign-out line for the identity that ended the session.
func recordSignOut(r *http.Request, store *auth.Store, auditor *audit.Logger, identity auth.Identity) {
	auditor.Record(r, audit.Event{
		Action:  audit.ActionSignOut,
		Outcome: audit.OutcomeAllowed,
		User:    identity.Name,
		Role:    identity.Role,
		Address: store.ClientAddress(r),
	})
}

func signOut(store *auth.Store, auditor *audit.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Who ended the session is read before it is ended: afterwards there is nothing left
		// to name. A sign-out with no valid session has no actor and records no sign-out, but
		// a refused bearer credential is recorded even though the cookie is still cleared
		// (docs/adr/0018).
		result := store.Bearer(r)
		if result.Presented {
			if result.OK {
				recordSignOut(r, store, auditor, result.Identity)
			} else {
				recordBearerRefusal(r, store, auditor, result)
			}
		} else if identity, ok := store.Current(r); ok {
			recordSignOut(r, store, auditor, identity)
		}
		store.End(w, r)
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

func recoverer(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if rec := recover(); rec != nil {
					log.Error("http handler panic", "panic", rec, "path", r.URL.Path)
					http.Error(w, "internal server error", http.StatusInternalServerError)
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}
