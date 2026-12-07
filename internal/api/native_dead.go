package api

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/gohorizon/gohorizon/internal/audit"
	"github.com/gohorizon/gohorizon/internal/auth"
	"github.com/gohorizon/gohorizon/internal/jobs"
)

// nativeJobIdentity reads the pipeline and the dead entry's id from the path. Both must be single
// names, as a failed job's id is.
func nativeJobIdentity(w http.ResponseWriter, r *http.Request) (string, string, bool) {
	pipeline := strings.TrimSpace(chi.URLParam(r, "pipeline"))
	identity := strings.TrimSpace(chi.URLParam(r, "job"))
	if pipeline == "" || identity == "" || strings.HasPrefix(identity, "-") || strings.ContainsAny(identity, "\x00\r\n\t") {
		writeError(w, http.StatusBadRequest, "the path must name one native pipeline and one dead job in it")
		return "", "", false
	}
	return pipeline, identity, true
}

// requeueDeadJob moves one dead-lettered entry of a native pipeline back to its job stream
// (docs/adr/0017). The work is queued rather than done, so the answer is 202.
func requeueDeadJob(provider Provider, store *auth.Store, log *slog.Logger, auditor *audit.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		pipeline, identity, ok := nativeJobIdentity(w, r)
		if !ok {
			return
		}
		requeued, source, err := provider.RequeueDeadJob(r.Context(), pipeline, identity)
		if err != nil {
			nativeJobError(w, r, store, log, auditor, audit.ActionNativeJobRequeue, pipeline, identity, "requeue", err)
			return
		}
		recordNativeJob(r, store, auditor, audit.ActionNativeJobRequeue, audit.OutcomeAllowed,
			"pipeline "+pipeline+", dead entry "+identity+", source "+source+", new entry "+requeued)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusAccepted, map[string]string{"pipeline": pipeline, "job": identity, "requeued": requeued})
	}
}

// purgeDeadJob removes one dead-lettered entry of a native pipeline and nothing else
// (docs/adr/0017). The record is gone when the service answers, so this is a 200.
func purgeDeadJob(provider Provider, store *auth.Store, log *slog.Logger, auditor *audit.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		pipeline, identity, ok := nativeJobIdentity(w, r)
		if !ok {
			return
		}
		if err := provider.PurgeDeadJob(r.Context(), pipeline, identity); err != nil {
			nativeJobError(w, r, store, log, auditor, audit.ActionNativeJobPurge, pipeline, identity, "purge", err)
			return
		}
		recordNativeJob(r, store, auditor, audit.ActionNativeJobPurge, audit.OutcomeAllowed,
			"pipeline "+pipeline+", dead entry "+identity)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]string{"pipeline": pipeline, "job": identity})
	}
}

// nativeJobError maps a refused or failed native action onto its answer and its record. A refusal
// names its reason in both, so the record says why nothing was done.
func nativeJobError(w http.ResponseWriter, r *http.Request, store *auth.Store, log *slog.Logger, auditor *audit.Logger, action, pipeline, identity, verb string, err error) {
	switch {
	case errors.Is(err, jobs.ErrNoNativePipeline):
		refuseNativeJob(w, r, store, auditor, action, pipeline, identity, http.StatusNotFound,
			"the service runs no native pipeline named "+pipeline, "native pipeline not found")
	case errors.Is(err, jobs.ErrDeadJobNotFound):
		refuseNativeJob(w, r, store, auditor, action, pipeline, identity, http.StatusNotFound,
			"the dead-letter stream no longer holds "+identity, "dead job not found")
	case errors.Is(err, jobs.ErrDeadJobRefused):
		reason := strings.TrimPrefix(err.Error(), jobs.ErrDeadJobRefused.Error()+": ")
		refuseNativeJob(w, r, store, auditor, action, pipeline, identity, http.StatusConflict,
			"the job cannot be "+verb+"d: "+reason, "the job cannot be "+verb+"d")
	case errors.Is(err, jobs.ErrDeadJobChanged):
		refuseNativeJob(w, r, store, auditor, action, pipeline, identity, http.StatusConflict,
			"the dead entry "+identity+" changed after it was read, so nothing was "+verb+"d; read it again before deciding",
			"the dead entry changed since it was read")
	default:
		log.Warn("native dead job "+verb, "pipeline", pipeline, "job", identity, "error", err)
		message := "the service could not " + verb + " the job"
		refuseNativeJob(w, r, store, auditor, action, pipeline, identity, http.StatusServiceUnavailable, message, message)
	}
}

// refuseNativeJob records a refused native action and answers with its reason.
func refuseNativeJob(w http.ResponseWriter, r *http.Request, store *auth.Store, auditor *audit.Logger, action, pipeline, identity string, status int, detail, message string) {
	recordNativeJob(r, store, auditor, action, audit.OutcomeRefused, "pipeline "+pipeline+", dead entry "+identity+": "+detail)
	writeError(w, status, message)
}

// recordNativeJob writes the record every native dead-letter action leaves, with the actor and the
// address the request came from. The payload is never part of it (docs/adr/0010, docs/adr/0017).
func recordNativeJob(r *http.Request, store *auth.Store, auditor *audit.Logger, action, outcome, detail string) {
	me, _ := store.Current(r)
	auditor.Record(r, audit.Event{
		Action:  action,
		Outcome: outcome,
		User:    me.Name,
		Role:    me.Role,
		Address: store.ClientAddress(r),
		Detail:  detail,
	})
}
