package api

import (
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/gohorizon/gohorizon/internal/audit"
	"github.com/gohorizon/gohorizon/internal/auth"
	"github.com/gohorizon/gohorizon/internal/jobs"
)

// nativeTarget is the dead entry an action names: its pipeline, in the application that owns it, and
// its id. Pipeline names are only unique inside an application.
type nativeTarget struct {
	application string
	pipeline    string
	job         string
}

// String is the target as the audit record names it.
func (t nativeTarget) String() string {
	return "application " + t.application + ", pipeline " + t.pipeline + ", dead entry " + t.job
}

// nativeJobTarget reads the application, pipeline and dead entry's id from the path. Each must be a
// single name, as a failed job's id is.
func nativeJobTarget(w http.ResponseWriter, r *http.Request) (nativeTarget, bool) {
	target := nativeTarget{
		application: strings.TrimSpace(chi.URLParam(r, "application")),
		pipeline:    strings.TrimSpace(chi.URLParam(r, "pipeline")),
		job:         strings.TrimSpace(chi.URLParam(r, "job")),
	}
	if target.application == "" || target.pipeline == "" || target.job == "" || strings.HasPrefix(target.job, "-") || strings.ContainsAny(target.job, "\x00\r\n\t") {
		writeError(w, http.StatusBadRequest, "the path must name one application, one of its native pipelines and one dead job in it")
		return nativeTarget{}, false
	}
	return target, true
}

// deadJobCursorRE is the shape of a dead-letter stream id, which is the cursor a page hands to the next.
var deadJobCursorRE = regexp.MustCompile(`^[0-9]+-[0-9]+$`)

// deadJobView is one dead entry as the list shows it: its id, the job it came from, how many attempts
// it used, the category of the failure that parked it, and when. Neither the payload nor the failure's
// reason is part of it: the reason can carry the job's data (docs/adr/0017).
type deadJobView struct {
	ID       string    `json:"id"`
	SourceID string    `json:"source_id"`
	Attempts int       `json:"attempts"`
	Category string    `json:"category"`
	DeadAt   time.Time `json:"dead_at"`
}

// deadJobsResponse is one page of a native pipeline's dead-letter stream, newest first. NextBefore is
// the cursor for the page after it, empty on the last page.
type deadJobsResponse struct {
	Application string        `json:"application"`
	Pipeline    string        `json:"pipeline"`
	DeadJobs    []deadJobView `json:"dead_jobs"`
	NextBefore  string        `json:"next_before"`
}

// listDeadJobs answers one page of a native pipeline's dead-letter stream. It is a read, so any signed-in
// role may ask (docs/adr/0017).
func listDeadJobs(provider Provider, log *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		application := strings.TrimSpace(chi.URLParam(r, "application"))
		pipeline := strings.TrimSpace(chi.URLParam(r, "pipeline"))
		if application == "" || pipeline == "" {
			writeError(w, http.StatusBadRequest, "the path must name one application and one of its native pipelines")
			return
		}

		query := r.URL.Query()
		limit := jobs.DefaultDeadJobsLimit
		if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 1 || parsed > jobs.MaxDeadJobsLimit {
				writeError(w, http.StatusBadRequest, "limit must be between 1 and "+strconv.Itoa(jobs.MaxDeadJobsLimit))
				return
			}
			limit = parsed
		}
		before := strings.TrimSpace(query.Get("before"))
		if before != "" && !deadJobCursorRE.MatchString(before) {
			writeError(w, http.StatusBadRequest, "before must be the next_before cursor of a previous page")
			return
		}

		page, err := provider.ListDeadJobs(r.Context(), application, pipeline, before, limit)
		if err != nil {
			if errors.Is(err, jobs.ErrNoNativePipeline) {
				writeError(w, http.StatusNotFound, "the service runs no native pipeline named "+pipeline+" in application "+application)
				return
			}
			log.Warn("list native dead jobs", "application", application, "pipeline", pipeline, "error", err)
			writeError(w, http.StatusServiceUnavailable, "could not read the dead-letter stream")
			return
		}

		views := make([]deadJobView, 0, len(page.Jobs))
		for _, job := range page.Jobs {
			views = append(views, deadJobView{ID: job.ID, SourceID: job.SourceID, Attempts: job.Attempts, Category: job.Category, DeadAt: job.DeadAt})
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, deadJobsResponse{Application: application, Pipeline: pipeline, DeadJobs: views, NextBefore: page.NextBefore})
	}
}

// requeueDeadJob moves one dead-lettered entry of a native pipeline back to its job stream
// (docs/adr/0017). The work is queued rather than done, so the answer is 202.
func requeueDeadJob(provider Provider, store *auth.Store, log *slog.Logger, auditor *audit.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		target, ok := nativeJobTarget(w, r)
		if !ok {
			return
		}
		requeued, source, err := provider.RequeueDeadJob(r.Context(), target.application, target.pipeline, target.job)
		if err != nil {
			nativeJobError(w, r, store, log, auditor, audit.ActionNativeJobRequeue, target, "requeue", err)
			return
		}
		recordNativeJob(r, store, auditor, audit.ActionNativeJobRequeue, audit.OutcomeAllowed,
			target.String()+", source "+source+", new entry "+requeued)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusAccepted, map[string]string{"application": target.application, "pipeline": target.pipeline, "job": target.job, "requeued": requeued})
	}
}

// purgeDeadJob removes one dead-lettered entry of a native pipeline and nothing else
// (docs/adr/0017). The record is gone when the service answers, so this is a 200.
func purgeDeadJob(provider Provider, store *auth.Store, log *slog.Logger, auditor *audit.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		target, ok := nativeJobTarget(w, r)
		if !ok {
			return
		}
		if err := provider.PurgeDeadJob(r.Context(), target.application, target.pipeline, target.job); err != nil {
			nativeJobError(w, r, store, log, auditor, audit.ActionNativeJobPurge, target, "purge", err)
			return
		}
		recordNativeJob(r, store, auditor, audit.ActionNativeJobPurge, audit.OutcomeAllowed, target.String())
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]string{"application": target.application, "pipeline": target.pipeline, "job": target.job})
	}
}

// nativeJobError maps a refused or failed native action onto its answer and its record. A refusal
// names its reason in both, so the record says why nothing was done.
func nativeJobError(w http.ResponseWriter, r *http.Request, store *auth.Store, log *slog.Logger, auditor *audit.Logger, action string, target nativeTarget, verb string, err error) {
	switch {
	case errors.Is(err, jobs.ErrNoNativePipeline):
		refuseNativeJob(w, r, store, auditor, action, target, http.StatusNotFound,
			"the service runs no native pipeline named "+target.pipeline+" in application "+target.application, "native pipeline not found")
	case errors.Is(err, jobs.ErrDeadJobNotFound):
		refuseNativeJob(w, r, store, auditor, action, target, http.StatusNotFound,
			"the dead-letter stream no longer holds "+target.job, "dead job not found")
	case errors.Is(err, jobs.ErrDeadJobChanged):
		refuseNativeJob(w, r, store, auditor, action, target, http.StatusConflict,
			"the dead entry "+target.job+" changed after it was read, so nothing was "+verb+"d; read it again before deciding",
			"the dead entry changed since it was read")
	case errors.Is(err, jobs.ErrDeadJobRefused):
		reason := strings.TrimPrefix(err.Error(), jobs.ErrDeadJobRefused.Error()+": ")
		refuseNativeJob(w, r, store, auditor, action, target, http.StatusConflict,
			"the job cannot be "+verb+"d: "+reason, "the job cannot be "+verb+"d")
	default:
		log.Warn("native dead job "+verb, "application", target.application, "pipeline", target.pipeline, "job", target.job, "error", err)
		message := "the service could not " + verb + " the job"
		refuseNativeJob(w, r, store, auditor, action, target, http.StatusServiceUnavailable, message, message)
	}
}

// refuseNativeJob records a refused native action and answers with its reason.
func refuseNativeJob(w http.ResponseWriter, r *http.Request, store *auth.Store, auditor *audit.Logger, action string, target nativeTarget, status int, detail, message string) {
	recordNativeJob(r, store, auditor, action, audit.OutcomeRefused, target.String()+": "+detail)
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
		Detail:  withVia(detail, me),
	})
}
