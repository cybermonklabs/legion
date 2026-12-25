package api

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// RepositoryGate resolves a browser's viewer and checks repository ownership through the system
// store before the router reads facts, installation state or GitHub.
func (deps *Deps) RepositoryGate(ctx context.Context, login, repository string) (hidden, held bool, err error) {
	if deps.System == nil || deps.System.Pool == nil {
		return true, true, nil
	}
	viewer, err := access.Resolve(ctx, deps.System.Pool, model.BrowserActor(login))
	if err != nil {
		return false, false, fmt.Errorf("resolve the repository viewer: %w", err)
	}
	return deps.repositoryGateForViewer(ctx, viewer, repository)
}

func (deps *Deps) repositoryGateForViewer(ctx context.Context, viewer model.Viewer, repository string) (hidden, held bool, err error) {
	if deps.System == nil || deps.System.Pool == nil {
		return true, true, nil
	}
	project, err := deps.System.RepositoryOwner(ctx, repository)
	if err != nil {
		return false, false, fmt.Errorf("read the repository's owner: %w", err)
	}
	held = viewer.AnyPrivate || viewer.Restricted
	if project == "" {
		return !viewer.Open, held, nil
	}
	return !viewerReads(viewer, project), held, nil
}
