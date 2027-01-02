package usecases

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/projects"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	apilegion "github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// ProjectOperations binds the read of one project to a handler that runs on the server that server answers.
func ProjectOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{routing.Bind(projects.Read, projectHandlers{server}.read, routing.Hooks{})}
}

type projectHandlers struct{ server func() *core.Server }

func (h projectHandlers) read(ctx context.Context, in *projects.ReadInput) (*projects.Answer, error) {
	caller, _, err := in.Callers().Admitted()
	if err != nil {
		return nil, err
	}
	namesPeople := core.RouteScopeRefusal(caller.(model.Actor).Credential, core.V2PersonScope) == nil
	var answer projects.Project
	// A write of a source changes its two parts in one transaction, and two statements read them. One snapshot keeps a
	// read between the two from showing one part new and the other old. It also holds the caller's grants, since a caller
	// can lose the project after the gate.
	err = h.server().StoreOf(ctx).Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, viewer, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		if !slices.Contains(viewer.Sees, in.Key) {
			return core.ErrProjectNotFound()
		}
		answer, err = readProject(ctx, tx, in, viewer.Restricted, namesPeople)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &projects.Answer{Body: answer}, nil
}

func readProject(ctx context.Context, q core.Queryer, in *projects.ReadInput, limited, namesPeople bool) (projects.Project, error) {
	answer := projects.Project{Key: in.Key, LeftOut: []string{}}
	if limited {
		answer.LeftOut = projects.LeftOutOfLimited
	} else {
		facts, assignee, err := apiaccess.ReadProject(ctx, q, in.Key)
		if err != nil {
			return answer, err
		}
		answer.Facts = &facts
		if namesPeople {
			answer.DefaultAssignee = &assignee
		} else {
			answer.LeftOut = []string{"default_assignee"}
		}
	}
	if slices.Contains(in.Include, "sources") {
		sources, err := checks.ProjectSources(ctx, q, in.Key)
		if err != nil {
			return answer, err
		}
		answer.Sources = &sources
	}
	if slices.Contains(in.Include, "labels") {
		labels, err := apiissues.ProjectLabels(ctx, q, in.Key)
		if err != nil {
			return answer, err
		}
		answer.Labels = &labels
	}
	if slices.Contains(in.Include, "daemon") {
		daemon, err := apiaccess.ReadProjectDaemon(ctx, q, in.Key)
		if err != nil {
			return answer, err
		}
		answer.DaemonPart = daemon
	}
	if slices.Contains(in.Include, "controller") {
		held, err := apilegion.ProjectController(ctx, q, in.Key)
		if err != nil {
			return answer, err
		}
		answer.ControllerPart = &projects.ControllerPart{Controller: projects.Controller(held)}
	}
	return answer, nil
}
