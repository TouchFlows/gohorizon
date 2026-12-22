package supervisor

import (
	"context"
	"fmt"

	"github.com/gohorizon/gohorizon/internal/jobs"
)

// nativeDeadPipeline is a pipeline or route source whose dead-letter stream is offered to operators.
// A runner and a router both satisfy it, so the API and the health report act on either without
// treating a route source as a pipeline this process executes.
type nativeDeadPipeline interface {
	Application() string
	Pipeline() string
	RequeueDeadJob(ctx context.Context, id string) (requeued, sourceID string, err error)
	PurgeDeadJob(ctx context.Context, id string) error
	ListDeadJobs(ctx context.Context, before string, limit int) (jobs.DeadJobsPage, error)
}

// NativePipelines names the native pipelines and route sources this service reads, in configuration
// order, each with the application that owns it. It is empty when no application configures one,
// which is when the dead-letter actions are not offered (docs/adr/0017).
func (s *Service) NativePipelines() []jobs.NativePipeline {
	pipelines := make([]jobs.NativePipeline, 0, len(s.pipelines)+len(s.routers))
	for _, runner := range s.pipelines {
		pipelines = append(pipelines, jobs.NativePipeline{Application: runner.Application(), Pipeline: runner.Pipeline()})
	}
	for _, router := range s.routers {
		pipelines = append(pipelines, jobs.NativePipeline{Application: router.Application(), Pipeline: router.Pipeline()})
	}
	return pipelines
}

// RequeueDeadJob moves one dead-lettered entry of a native pipeline or route source back to its
// job stream. It returns the new entry's id and the id the entry had on the job stream (docs/adr/0017).
func (s *Service) RequeueDeadJob(ctx context.Context, application, pipeline, id string) (string, string, error) {
	target, err := s.nativeDeadPipeline(application, pipeline)
	if err != nil {
		return "", "", err
	}
	return target.RequeueDeadJob(ctx, id)
}

// PurgeDeadJob removes one dead-lettered entry of a native pipeline or route source (docs/adr/0017).
func (s *Service) PurgeDeadJob(ctx context.Context, application, pipeline, id string) error {
	target, err := s.nativeDeadPipeline(application, pipeline)
	if err != nil {
		return err
	}
	return target.PurgeDeadJob(ctx, id)
}

// ListDeadJobs reads one page of a native pipeline's or route source's dead-letter stream in an
// application, newest first (docs/adr/0017).
func (s *Service) ListDeadJobs(ctx context.Context, application, pipeline, before string, limit int) (jobs.DeadJobsPage, error) {
	target, err := s.nativeDeadPipeline(application, pipeline)
	if err != nil {
		return jobs.DeadJobsPage{}, err
	}
	return target.ListDeadJobs(ctx, before, limit)
}

// nativeDeadPipeline finds the runner or router of a pipeline in an application. Both names must
// match, so the same pipeline name in another application is never acted on by mistake, and an
// unknown pair is refused before Redis is touched.
func (s *Service) nativeDeadPipeline(application, pipeline string) (nativeDeadPipeline, error) {
	for _, runner := range s.pipelines {
		if runner.Application() == application && runner.Pipeline() == pipeline {
			return runner, nil
		}
	}
	for _, router := range s.routers {
		if router.Application() == application && router.Pipeline() == pipeline {
			return router, nil
		}
	}
	return nil, fmt.Errorf("%w: application %q, pipeline %q", jobs.ErrNoNativePipeline, application, pipeline)
}
