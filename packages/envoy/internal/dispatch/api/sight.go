package api

import (
	"context"

	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/asof"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func holdListedProject(ctx context.Context, viewer model.Viewer, listed string) {
	if lazy, carried := ctx.Value(core.RequestViewerKey{}).(*core.LazyViewer); carried {
		core.HoldListed(lazy, viewer, listed)
	}
}

func seenReferences(ctx context.Context, read refs.References) refs.References {
	viewer, held := core.ViewerFrom(ctx)
	if !held || access.SeesEveryRow(viewer) {
		return read
	}
	noProject := func(link model.ReferenceLink) bool { return link.Node.Project == "" }
	read.Links = slices.DeleteFunc(slices.Clone(read.Links), noProject)
	read.LinkedFrom = slices.DeleteFunc(slices.Clone(read.LinkedFrom), noProject)
	return read
}

func seenOutgoing(ctx context.Context, outgoing []model.OutgoingReference) []model.OutgoingReference {
	seen := core.ReferenceSeen(ctx)
	return slices.DeleteFunc(outgoing, func(edge model.OutgoingReference) bool {
		return edge.Artifact != nil && !seen(edge.Artifact.Project)
	})
}

func seenReferencedBy(ctx context.Context, referencedBy []model.ReferencedBy) []model.ReferencedBy {
	seen := core.ReferenceSeen(ctx)
	return slices.DeleteFunc(referencedBy, func(edge model.ReferencedBy) bool { return !seen(edge.Project) })
}

// GitHubReader is what one signed-in person may read through the GitHub proxy, which the router
// serves beside the table and so with no viewer of the table's.
type GitHubReader struct {
	database *store.Store
	viewer   model.Viewer
}

// ReadGitHubReader reads what the person signed in as login may see.
func ReadGitHubReader(ctx context.Context, database *store.Store, login string) (GitHubReader, error) {
	defer core.AuthTimeOf(ctx).Span()()
	viewer, err := access.Resolve(ctx, database.Pool, model.Actor{Kind: "user", ID: login, Credential: &model.Credential{}})
	return GitHubReader{database: database, viewer: viewer}, err
}

// Restricted reports whether the reader is a restricted member, whom the proxy refuses.
func (g GitHubReader) Restricted() bool { return g.viewer.Restricted }

// HidesPullRequest reports whether the stored pull request number of repository belongs to an issue
// of a project that the reader does not see. It reads nothing for a reader who sees every project.
func (g GitHubReader) HidesPullRequest(ctx context.Context, repository string, number int) (bool, error) {
	if access.SeesEveryRow(g.viewer) {
		return false, nil
	}
	defer core.AuthTimeOf(ctx).Span()()
	var hidden bool
	if err := g.database.Pool.QueryRow(ctx, `select exists (select 1 from pull_request_heads head
		where lower(head.repo) = lower($1) and head.number = $2 and `+access.IssueKeyHiddenClause("head.issue_key", "$3")+`)`,
		repository, number, access.VisibilityArgument(g.viewer)).Scan(&hidden); err != nil {
		return false, fmt.Errorf("read whether the caller sees the issue of a pull request: %w", err)
	}
	return hidden, nil
}

// check's (withinProjectScope, F0's R-35), and the credential's list decides it, with what its
func (s *server) holdToSight(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	held := s.refuseOwnerlessComment(route, s.holdToSightClass(route, next))
	if holdsEveryCaller(route) {
		return held
	}
	return func(w http.ResponseWriter, r *http.Request) {
		listed, scoped, err := s.CallerProject(r)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if scoped {
			r, viewer, resolved, err := s.RequestViewerOf(r)
			if err != nil {
				s.WriteAuthenticationError(w, r, err)
				return
			}
			if resolved {
				holdListedProject(r.Context(), viewer, listed)
			}
			next(w, r)
			return
		}
		held(w, r)
	}
}

func holdsEveryCaller(route core.ApiRoute) bool {
	return route.Method == http.MethodGet || route.Scope != core.ScopeProjectForAPI || sightHoldsNoRow(route.Sight)
}

func sightHoldsNoRow(sight core.SightClassForAPI) bool {
	return sight == core.SightOwnForAPI || sight == core.SightDeploymentForAPI
}

func (s *server) holdToSightClass(route core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	name := route.Method + " " + route.Pattern
	switch route.Sight {
	case core.SightOwnForAPI, core.SightDeploymentForAPI:
		return next
	case core.SightFilteredForAPI:
		return s.carryViewer(next)
	case core.SightUntilPrivateForAPI, core.SightOpenOnlyForAPI:
		message, _ := sightClassMessage(route)
		return s.HoldOpenViewer(message, next)
	case core.SightPathForAPI, core.SightProjectSettingsForAPI:
		if s.heldByTheHiddenTargetCheck(route) {
			// The hidden-target check outside (withinSeenTarget) holds the row this path names to
			return s.carryViewer(next)
		}
		if _, addressed := core.SightRows[route.ProjectOf]; !addressed {
			return func(w http.ResponseWriter, r *http.Request) {
				s.WriteHandlerError(w, r, fmt.Errorf("%s is classed %s and its path names no row", name, core.SightPathForAPI))
			}
		}
		return func(w http.ResponseWriter, r *http.Request) {
			caller, human, _ := core.AdmittedCallerOf(r)
			if browserRefusedLater(route, human) {
				next(w, r)
				return
			}
			r, viewer, resolved, err := s.RequestViewerOf(r)
			if err != nil {
				s.WriteAuthenticationError(w, r, err)
				return
			}
			if s.sightPassesUnread(route, r.PathValue("key"), caller, human, viewer, resolved) {
				next(w, r)
				return
			}
			refusal, err := sightRowRefusal(r.Context(), s.Deps.Store.Pool, route, r, caller, viewer)
			if err == nil {
				err = refusal
			}
			if err != nil {
				s.WriteMissingMessage(w, r, err)
				return
			}
			next(w, r)
		}
	}
	return next
}

func sightReadsPathRow(sight core.SightClassForAPI) bool {
	return sight == core.SightPathForAPI || sight == core.SightProjectSettingsForAPI
}

func browserRefusedLater(route core.ApiRoute, human bool) bool {
	return human && core.CallerKindFactsOf(route.Caller.Kind).BrowserLate
}

func (s *server) sightPassesUnread(route core.ApiRoute, key string, caller model.Actor, human bool, viewer model.Viewer, resolved bool) bool {
	return !resolved || access.SeesEveryRow(viewer) ||
		route.PrivacyStoresReach && s.PrivacyStoreOf(caller) != "" ||
		route.AdminsReach && core.AdminReachesCaller(viewer, caller, human, key, s.Deps.Admins) ||
		route.AccessAccountsReach && core.ListsServiceAccount(caller, s.Deps.AccessAccounts)
}

func sightRowRefusal(ctx context.Context, q core.Queryer, route core.ApiRoute, path core.PathValues, caller model.Actor, viewer model.Viewer) (refusal, err error) {
	found, sees, err := core.ReadSightRow(asof.WithoutCut(ctx), q, route.ProjectOf, path, viewer)
	if err != nil || found && sees {
		return nil, err
	}
	code, message := core.SightNotFound(route.ProjectOf, route.IDs)
	refusal = core.Errorf(code, "%s", message)
	if route.SendsOnLaterPost && core.CredentialProvesSession(caller) {
		return core.MissingMessageRefusal(ctx, q, path.PathValue("id"), refusal)
	}
	return refusal, nil
}

func (s *server) carryViewer(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r, _, _, err := s.RequestViewerOf(r)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		next(w, r)
	}
}

func (s *server) holdUntilPrivate(what string, viewerOf func(*http.Request) (*http.Request, model.Viewer, bool, error),
	refuse func(http.ResponseWriter, *http.Request, error), next http.HandlerFunc) http.HandlerFunc {
	return s.HoldForFullMembers(sightUntilPrivateMessage(what), viewerOf, refuse, next)
}

func (s *server) documentSocketViewer(r *http.Request) (*http.Request, model.Viewer, bool, error) {
	reader, judged := r.Context().Value(documentSocketReaderKey{}).(documentSocketReader)
	if !judged || s.Deps.Store == nil {
		return r, model.Viewer{}, false, nil
	}
	epoch := s.SocketAccess.Epoch()
	r = core.RequestWithViewer(r, reader.actor)
	viewer, err := s.RequestViewer(r.Context())
	if err != nil {
		return r, model.Viewer{}, false, err
	}
	return r.WithContext(context.WithValue(r.Context(), liveSocketReadKey{}, core.LiveSocketRead{Epoch: epoch, Viewer: &viewer})), viewer, true, nil
}

func sightClassRefusal(route core.ApiRoute, viewer model.Viewer) error {
	if message, held := sightClassMessage(route); held {
		return core.FullMemberRefusal(message, viewer)
	}
	return nil
}

func sightClassMessage(route core.ApiRoute) (string, bool) {
	name := route.Method + " " + route.Pattern
	switch route.Sight {
	case core.SightUntilPrivateForAPI:
		return sightUntilPrivateMessage(name), true
	case core.SightOpenOnlyForAPI:
		return name + " is served to no restricted member", true
	}
	return "", false
}

func sightUntilPrivateMessage(what string) string {
	return what + " does not yet hold what it answers to the projects its caller sees, so it answers no restricted member"
}

func sightClassRefusals(routes []core.ApiRoute) []string {
	var refused []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		_, addressed := core.SightRows[route.ProjectOf]
		pathHeld := sightReadsPathRow(route.Sight)
		switch {
		case route.Sight == sightUnset:
			refused = append(refused, name+": no sight class (its declaration's Sight)")
		case route.Sight == core.SightProjectSettingsForAPI && (route.Method == http.MethodGet || route.ProjectOf != core.ProjectPathProjectForAPI):
			refused = append(refused, name+": classed sightProjectSettings, but is not a write addressed to a project")
		case pathHeld && !addressed:
			refused = append(refused, name+": classed "+route.Sight.String()+", and its path names no row whose sight is read (ProjectOf)")
		case core.CallerKindFactsOf(route.Caller.Kind).NoCredential && route.Sight != core.SightDeploymentForAPI:
			refused = append(refused, name+": a public route answers a caller with no credential, which sees no project's row, and states "+
				route.Sight.String()+", where sightDeployment is the one class it may state")
		case route.Method != http.MethodGet && route.Scope == core.ScopeProjectForAPI && !pathHeld:
			refused = append(refused, name+": a project's write states "+route.Sight.String()+
				", which does not hold the row its path names to its caller (sightPath)")
		case addressed && sightHoldsNoRow(route.Sight):
			refused = append(refused, name+": its path names a project's row, which no "+route.Sight.String()+" route reads")
		case addressed && (route.Sight == core.SightOpenOnlyForAPI || route.Sight == core.SightFilteredForAPI):
			refused = append(refused, name+": its path names a row, which "+route.Sight.String()+
				" serves without reading whether its caller sees that row (sightPath)")
		case route.AdminsReach && !slices.Contains(adminsReachRows, reachPath(route)):
			refused = append(refused, name+": AdminsReach lets a caller reach a project it does not see, "+
				"and this route is not a project's access record (adminsReachRows)")
		case route.AccessAccountsReach && !slices.Contains(accessAccountsReachRows, reachPath(route)):
			refused = append(refused, name+": AccessAccountsReach lets a caller reach a project it does not see, "+
				"and this route is not a project's membership answer (accessAccountsReachRows)")
		case route.PrivacyStoresReach && (route.Caller.Kind != core.CallerPrivacyStoreForAPI || !rowHeld(privacyStoresReachRows, route.Method, reachPath(route))):
			refused = append(refused, name+": PrivacyStoresReach is permitted only on the read of a project's privacy state and the write of an acknowledgement "+
				"(privacyStoresReachRows) whose caller kind is callerPrivacyStore")
		}
	}
	return refused
}

var (
	adminsReachRows         = []string{"/projects/{key}/access", "/projects/{key}/access/persons/{email}"}
	accessAccountsReachRows = []string{"/projects/{key}/membership"}
	privacyStoresReachRows  = map[string]string{core.ProjectPrivacyStatePattern: http.MethodGet, core.ProjectPrivacyAckPattern: http.MethodPut}
)

func rowHeld(rows map[string]string, method, path string) bool {
	held, named := rows[path]
	return named && held == method
}

func reachPath(route core.ApiRoute) string {
	path, ok := strings.CutPrefix(route.Pattern, core.VersionPrefix(route.Version))
	if !ok || route.Sight != core.SightPathForAPI || route.ProjectOf != core.ProjectPathProjectForAPI {
		return ""
	}
	return path
}
