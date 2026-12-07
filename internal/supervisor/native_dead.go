package supervisor

import (
	"context"
	"fmt"

	"github.com/gohorizon/gohorizon/internal/jobs"
)

// NativePipelines names the native pipelines this service runs, in configuration order. It is empty
// when the application configures none, which is when the dead-letter actions are not offered
// (docs/adr/0017).
func (s *Service) NativePipelines() []string {
	names := make([]string, 0, len(s.pipelines))
	for _, runner := range s.pipelines {
		names = append(names, runner.Pipeline())
	}
	return names
}

// RequeueDeadJob moves one dead-lettered entry of a native pipeline back to its job stream. It
// returns the new entry's id and the id the entry had on the job stream (docs/adr/0017).
func (s *Service) RequeueDeadJob(ctx context.Context, pipeline, id string) (string, string, error) {
	runner, err := s.nativeRunner(pipeline)
	if err != nil {
		return "", "", err
	}
	return runner.RequeueDeadJob(ctx, id)
}

// PurgeDeadJob removes one dead-lettered entry of a native pipeline (docs/adr/0017).
func (s *Service) PurgeDeadJob(ctx context.Context, pipeline, id string) error {
	runner, err := s.nativeRunner(pipeline)
	if err != nil {
		return err
	}
	return runner.PurgeDeadJob(ctx, id)
}

// DeadJobs lists the newest dead-lettered entries of a native pipeline, without their payloads
// (docs/adr/0017).
func (s *Service) DeadJobs(ctx context.Context, pipeline string, limit int) ([]jobs.DeadJob, error) {
	runner, err := s.nativeRunner(pipeline)
	if err != nil {
		return nil, err
	}
	return runner.ListDeadJobs(ctx, limit)
}

// nativeRunner finds the runner for a pipeline name, so an unknown name is refused before Redis is
// touched.
func (s *Service) nativeRunner(pipeline string) (*jobs.Runner, error) {
	for _, runner := range s.pipelines {
		if runner.Pipeline() == pipeline {
			return runner, nil
		}
	}
	return nil, fmt.Errorf("%w: %q", jobs.ErrNoNativePipeline, pipeline)
}
