package supervisor

import (
	"context"
	"fmt"

	"github.com/gohorizon/gohorizon/internal/jobs"
)

// NativePipelines names the native pipelines this service runs, in configuration order, each with the
// application that owns it. It is empty when no application configures one, which is when the
// dead-letter actions are not offered (docs/adr/0017).
func (s *Service) NativePipelines() []jobs.NativePipeline {
	pipelines := make([]jobs.NativePipeline, 0, len(s.pipelines))
	for _, runner := range s.pipelines {
		pipelines = append(pipelines, jobs.NativePipeline{Application: runner.Application(), Pipeline: runner.Pipeline()})
	}
	return pipelines
}

// RequeueDeadJob moves one dead-lettered entry of a native pipeline back to its job stream. It
// returns the new entry's id and the id the entry had on the job stream (docs/adr/0017).
func (s *Service) RequeueDeadJob(ctx context.Context, application, pipeline, id string) (string, string, error) {
	runner, err := s.nativeRunner(application, pipeline)
	if err != nil {
		return "", "", err
	}
	return runner.RequeueDeadJob(ctx, id)
}

// PurgeDeadJob removes one dead-lettered entry of a native pipeline (docs/adr/0017).
func (s *Service) PurgeDeadJob(ctx context.Context, application, pipeline, id string) error {
	runner, err := s.nativeRunner(application, pipeline)
	if err != nil {
		return err
	}
	return runner.PurgeDeadJob(ctx, id)
}

// ListDeadJobs reads one page of a native pipeline's dead-letter stream in an application, newest first
// (docs/adr/0017).
func (s *Service) ListDeadJobs(ctx context.Context, application, pipeline, before string, limit int) (jobs.DeadJobsPage, error) {
	runner, err := s.nativeRunner(application, pipeline)
	if err != nil {
		return jobs.DeadJobsPage{}, err
	}
	return runner.ListDeadJobs(ctx, before, limit)
}

// nativeRunner finds the runner of a pipeline in an application. Both names must match, so the same
// pipeline name in another application is never acted on by mistake, and an unknown pair is refused
// before Redis is touched.
func (s *Service) nativeRunner(application, pipeline string) (*jobs.Runner, error) {
	for _, runner := range s.pipelines {
		if runner.Application() == application && runner.Pipeline() == pipeline {
			return runner, nil
		}
	}
	return nil, fmt.Errorf("%w: application %q, pipeline %q", jobs.ErrNoNativePipeline, application, pipeline)
}
