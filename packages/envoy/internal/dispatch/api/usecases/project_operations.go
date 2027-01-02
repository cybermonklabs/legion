package usecases

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/projects"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	apilegion "github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// ProjectOperations binds the operations on one project to handlers that run on the server that server answers.
func ProjectOperations(server func() *core.Server) []routing.Binding {
	handle := projectHandlers{server}
	writes := routing.Hooks{Project: handle.projectOf}
	return []routing.Binding{
		routing.Bind(projects.Read, handle.read, routing.Hooks{}),
		routing.Bind(projects.SetSource, handle.setSource, writes),
		routing.Bind(projects.RemoveSource, handle.removeSource, writes),
		routing.Bind(projects.AddPerson, handle.addPerson, writes),
		routing.Bind(projects.RemovePerson, handle.removePerson, writes),
	}
}

type projectHandlers struct{ server func() *core.Server }

func (h projectHandlers) projectOf(ctx context.Context, path routing.PathValues) (string, bool, error) {
	s := h.server()
	return requestkit.Of(s).ProjectOfProject(ctx, s.Database(), path)
}

func (h projectHandlers) read(ctx context.Context, in *projects.ReadInput) (*projects.Answer, error) {
	s := h.server()
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	caller, _, err := in.Callers().Admitted()
	if err != nil {
		return nil, err
	}
	namesPeople := core.RouteScopeRefusal(caller.(model.Actor).Credential, core.V2PersonScope) == nil
	var answer projects.Project
	// A write of a source changes its two parts in one transaction, and two statements read them. One snapshot keeps a
	// read between the two from showing one part new and the other old.
	err = s.StoreOf(ctx).Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		answer, err = readProject(ctx, s, tx, in, viewer.Restricted, namesPeople)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &projects.Answer{Body: answer}, nil
}

func readProject(ctx context.Context, s *core.Server, q core.Queryer, in *projects.ReadInput, limited, namesPeople bool) (projects.Project, error) {
	answer := projects.Project{Key: in.Key}
	if limited {
		if _, err := s.LoadProject(ctx, q, in.Key); err != nil {
			return answer, err
		}
		answer.LeftOut = []string{"name", "open_asks", "gated_steps", "default_repository", "proven_sessions", "created_at", "default_assignee"}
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
		held, err := checks.ProjectSources(ctx, q, in.Key)
		if err != nil {
			return answer, err
		}
		sources := make([]projects.Source, 0, len(held))
		for _, source := range held {
			sources = append(sources, sourceAnswer(source))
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
		answer.DaemonPart = &projects.DaemonPart{}
		switch daemon, err := legion.GetSettings(ctx, q, in.Key); {
		case err == nil:
			answer.Daemon = &projects.Daemon{
				StateURL: daemon.StateURL, CreatedBy: core.VisibleActor(ctx, in.Key, daemon.CreatedBy), UpdatedAt: daemon.UpdatedAt,
			}
		case !errors.Is(err, legion.ErrNoSettings):
			return answer, err
		}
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

func (h projectHandlers) setSource(ctx context.Context, in *projects.SetSourceInput) (*projects.SourceAnswer, error) {
	actor, err := in.Callers().From(in.Body.Actor)
	if err != nil {
		return nil, err
	}
	var wanted checks.SourceBranches
	if part := in.Body.Architecture; part != nil {
		wanted.Architecture = &part.Branch
	}
	if part := in.Body.Spec; part != nil {
		wanted.Spec = &part.Branch
	}
	s := &checks.Server{Server: h.server()}
	source, err := s.SetProjectSource(ctx, actor.(model.Actor), in.Key, in.Owner, in.Repo, wanted)
	if err != nil {
		return nil, err
	}
	return &projects.SourceAnswer{Body: sourceAnswer(source)}, nil
}

func (h projectHandlers) removeSource(ctx context.Context, in *projects.RemoveSourceInput) (*struct{}, error) {
	actor, err := sourceRemover(in)
	if err != nil {
		return nil, err
	}
	s := &checks.Server{Server: h.server()}
	return nil, s.RemoveProjectSource(ctx, actor, in.Key, in.Owner, in.Repo)
}

func (h projectHandlers) addPerson(ctx context.Context, in *projects.PersonInput) (*projects.AccessAnswer, error) {
	return h.changePerson(ctx, in, (&apiaccess.Server{Server: h.server()}).AddProjectPerson)
}

func (h projectHandlers) removePerson(ctx context.Context, in *projects.PersonInput) (*projects.AccessAnswer, error) {
	return h.changePerson(ctx, in, (&apiaccess.Server{Server: h.server()}).RemoveProjectPerson)
}

func (h projectHandlers) changePerson(ctx context.Context, in *projects.PersonInput,
	change func(ctx context.Context, by model.Actor, key, email string) (model.ProjectAccess, error)) (*projects.AccessAnswer, error) {
	by, err := in.Callers().Person()
	if err != nil {
		return nil, err
	}
	answer, err := change(ctx, by.(model.Actor), in.Key, in.Email)
	if errors.Is(err, access.ErrPrincipalInput) {
		return nil, core.Errorf(apicode.InvalidInput, "path.email: %s", err)
	}
	if err != nil {
		return nil, err
	}
	return &projects.AccessAnswer{Body: answer}, nil
}

// sourceRemover is the writer that the body names, else the person of a credential that acts for one, else the
// session of the query.
func sourceRemover(in *projects.RemoveSourceInput) (model.Actor, error) {
	callers := in.Callers()
	var named *model.Actor
	if in.Body != nil {
		named = in.Body.Actor
	}
	if !core.ActorNamesWriter(named) {
		caller, _, err := callers.Admitted()
		if err != nil {
			return model.Actor{}, err
		}
		if core.RouteScopeRefusal(caller.(model.Actor).Credential, core.V2PersonScope) == nil {
			person, err := callers.Person()
			if err != nil {
				return model.Actor{}, err
			}
			return person.(model.Actor), nil
		}
		if session := strings.TrimSpace(in.Address().Query().Get("session")); session != "" {
			named = &model.Actor{Kind: "session", ID: session}
		}
	}
	actor, err := callers.From(named)
	if err != nil {
		return model.Actor{}, err
	}
	return actor.(model.Actor), nil
}

func sourceAnswer(source checks.ProjectSource) projects.Source {
	answer := projects.Source{Repo: source.Repo}
	if held := source.Architecture; held != nil {
		answer.Architecture = &projects.SourceArchitecture{
			Branch: held.Branch, Enabled: held.Enabled, CreatedBy: held.CreatedBy, CreatedAt: held.CreatedAt,
			LastSyncAt: held.LastSyncAt, LastCommit: held.LastCommit, LastError: held.LastError, Components: held.Components,
		}
	}
	if held := source.Spec; held != nil {
		answer.Spec = &projects.SourceSpec{
			Branch: held.Branch, Enabled: held.Enabled, CreatedBy: held.CreatedBy, CreatedAt: held.CreatedAt, UpdatedAt: held.UpdatedAt,
		}
	}
	return answer
}
