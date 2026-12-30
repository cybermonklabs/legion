package api

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) syncVisibleArchitectureSource(ctx context.Context, project, repo string) (model.ArchitectureSource, error) {
	read := func() (model.ArchitectureSource, error) {
		sources, err := querySources(ctx, s.Deps.Store.Pool, `where project_key = $1 and repo = $2`, project, repo)
		if err != nil {
			return model.ArchitectureSource{}, err
		}
		if len(sources) == 0 {
			return model.ArchitectureSource{}, architecture.ErrNoSource
		}
		return sources[0], nil
	}
	if _, err := read(); err != nil {
		return model.ArchitectureSource{}, err
	}
	synced, syncErr := s.Deps.Architecture.Sync(ctx, project, repo)
	source, err := read()
	if err != nil {
		return model.ArchitectureSource{}, err
	}
	if syncErr != nil && synced.Project == "" {
		return model.ArchitectureSource{}, syncErr
	}
	return source, syncErr
}
