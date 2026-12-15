package api

// sight.go is the gate every route of the table stands behind for what its caller sees: each route
// states a sight class (routeDecl.Sight, a routeRow's Sight), register refuses a table holding a
// route that states none or one its facts contradict (sightClassRefusals), and the mount wraps
// every route in the class it states (holdToSight). The rule of who sees a project and a
// conversation is the access package's, written once in SQL (access.ProjectClause and the clauses
// over thread rows); this file decides which of those rules a route meets before its handler runs.
//
// The viewer, what the request's caller sees (access.Resolve), is resolved once a request and
// carried on its context (viewerFrom), so the prefix layer, the gate and the handlers behind it
// (actingViewer, viewerOf) read one viewer.
//
// Main's own arm of every clause holds here too (access.SessionClause's R9): an open viewer of a
// deployment that holds no private project sees every row, so the gate reads no row for it, and a
// deployment that holds no private project and no restricted member answers every request as it
// did before the gate.

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// sightClass is what a caller that does not see a row a route reads or writes reaches, as the
// route's declaration states it.
type sightClass int

const (
	// sightUnset is a route that states no class, which register refuses to mount.
	sightUnset sightClass = iota
	// sightPath is a route whose path names one row (ProjectOf): a caller that does not see that
	// row is answered as for a row nobody holds, and every other caller reaches the handler, which
	// answers its own 404 for a row that does not exist (sightOf).
	sightPath
	// sightFiltered is a route whose handler's statements bind the caller's viewer themselves
	// (access.ProjectClause and the clauses over thread rows): search, the search records, the
	// search coverage and the answerer.
	sightFiltered
	// sightUntilPrivate is a route whose rows no statement holds to the caller's viewer yet: it is
	// served to an open viewer while no project is private, the arm main's clauses keep, and
	// refused 403 RESTRICTED_MEMBER to every other caller.
	sightUntilPrivate
	// sightOpenOnly is a route refused to a restricted member, 403 RESTRICTED_MEMBER, and served
	// to every other caller: the merge bot, the forward-merge read, GitHub's reads, the credential
	// decisions, the deployment's own writes, and the creates whose path names no row (an issue,
	// whose handler holds the project its body names to the caller's viewer, a project, and a file
	// of an agent's conversation).
	sightOpenOnly
	// sightOwn is a route that reads or writes the caller's own rows alone: who it is, its tokens,
	// its sign-ins and its definitions.
	sightOwn
	// sightDeployment is a route that reads or writes no row of a project or of a conversation:
	// the route indexes, the OpenAPI document, the block schema, the dashboard's builds and the
	// test hooks.
	sightDeployment
)

// String is the class as a route's declaration names it, for a refusal of the table and a test's
// message.
func (class sightClass) String() string {
	switch class {
	case sightPath:
		return "sightPath"
	case sightFiltered:
		return "sightFiltered"
	case sightUntilPrivate:
		return "sightUntilPrivate"
	case sightOpenOnly:
		return "sightOpenOnly"
	case sightOwn:
		return "sightOwn"
	case sightDeployment:
		return "sightDeployment"
	}
	return "sightUnset"
}

// viewerKey carries the viewer of a request's caller on its context (viewerFrom).
type viewerKey struct{}

// viewerFrom is the viewer ctx carries, and false where it carries none: a request the gate did not
// resolve one for, a caller that did not authenticate, or a context made apart from a request.
func viewerFrom(ctx context.Context) (model.Viewer, bool) {
	viewer, held := ctx.Value(viewerKey{}).(model.Viewer)
	return viewer, held
}

// viewerSeesEveryRow reports whether viewer sees every row without a statement reading one: the
// server's own viewer, and an open viewer of a deployment that holds no private project (R9).
func viewerSeesEveryRow(viewer model.Viewer) bool {
	return viewer.All || viewer.Open && !viewer.AnyPrivate
}

// viewerHidesRows reports whether ctx carries the viewer of a caller that does not see every row,
// whose writes hold each row their body names to what it sees (foreignDependencyTargets).
func viewerHidesRows(ctx context.Context) bool {
	viewer, held := viewerFrom(ctx)
	return held && !viewerSeesEveryRow(viewer)
}

// RestrictedMember reports whether login is a restricted member, for the router's routes beside
// the table, which resolve no viewer of the table's: the GitHub proxy refuses such a member.
func RestrictedMember(ctx context.Context, database *store.Store, login string) (bool, error) {
	kind, err := access.MemberKind(ctx, database.Pool, login)
	return kind == model.MemberRestricted, err
}

// requestViewer is r carrying what its caller sees, and that viewer: the one r carries already,
// else access.Resolve over the caller optionalActor resolves, carried beside that caller
// (resolvedCallerKey) so no layer behind resolves either again. resolved is false, with r carrying
// its caller's refusal, for a caller that did not authenticate, whose refusal a layer behind it
// writes, and for a server with no store, which reads no row at all.
func (s *server) requestViewer(r *http.Request) (*http.Request, model.Viewer, bool, error) {
	if viewer, held := viewerFrom(r.Context()); held {
		return r, viewer, true, nil
	}
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return r, model.Viewer{}, false, nil
	}
	if _, decided := r.Context().Value(resolvedCallerKey{}).(resolvedCaller); !decided {
		r = s.withResolvedCaller(r)
	}
	actor, _, err := s.optionalActor(r)
	if err != nil {
		return r, model.Viewer{}, false, nil
	}
	viewer, err := access.Resolve(asof.WithoutCut(r.Context()), s.deps.Store.Pool, actor)
	switch {
	case errors.Is(err, access.ErrUnresolvedActor):
		return r, model.Viewer{}, false, nil
	case err != nil:
		return r, model.Viewer{}, false, err
	}
	return r.WithContext(context.WithValue(r.Context(), viewerKey{}, viewer)), viewer, true, nil
}

// holdToSight wraps one route of the table in the hold its sight class states. register mounts
// every route inside it (routeHandler), and refuses a table whose classes it cannot hold
// (sightClassRefusals). A route a test builds by hand states no class, and is returned as it is.
//
// It runs inside the prefix layer, which has rewritten an id written short into the whole id of a
// row the caller sees (resolveIDPrefixes), so the row it reads is the row the handler reads. On a
// write it runs inside the login, sign-in and session checks, and outside the project check, the
// keyed layer, the body's spool and the route's decoder. So for a caller that does not see every
// row, a sightPath route answers a row the caller does not see and a row nobody holds with one
// answer before any of those reads the request: to a project-scoped credential's write, the
// project check's 403 PROJECT_SCOPE, its answer to a row nobody holds; to every other caller the
// gate's own 404 (sightNotFound). No idempotency key is claimed, the route decodes no body, and no
// header or word of the route's own answer tells the two apart. (The outer drain still reads what
// is left of the body while the answer is written, alike for both.)
func (s *server) holdToSight(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	name := route.Method + " " + route.Pattern
	switch route.Sight {
	case sightOwn, sightDeployment:
		return next
	case sightFiltered:
		return func(w http.ResponseWriter, r *http.Request) {
			r, _, _, err := s.requestViewer(r)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			next(w, r)
		}
	case sightUntilPrivate:
		return s.holdUntilPrivate(name, s.requestViewer, next)
	case sightOpenOnly:
		return func(w http.ResponseWriter, r *http.Request) {
			r, viewer, resolved, err := s.requestViewer(r)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if resolved && viewer.Restricted {
				writeError(w, r, apicode.RestrictedMember, name+" is served to no restricted member")
				return
			}
			next(w, r)
		}
	case sightPath:
		read, addressed := s.sightOf(route.ProjectOf)
		if !addressed {
			// register refuses such a table (sightClassRefusals); a route built by hand is
			// refused here all the same, so nothing reaches a handler unjudged.
			return func(w http.ResponseWriter, r *http.Request) {
				s.writeHandlerError(w, r, fmt.Errorf("%s is classed %s and its path names no row", name, sightPath))
			}
		}
		notFound, noun := sightNotFound(route)
		bearerOnly := route.Auth == authBearer
		projectWrite := route.Method != http.MethodGet && route.Scope == scopeProject
		return func(w http.ResponseWriter, r *http.Request) {
			if presented, _ := s.credentialOf(r); bearerOnly && presented == credentialSignIn {
				// The route refuses a browser whatever row its path names, so the gate answers
				// it no row's sight: a refusal of its own would tell a hidden row from a missing
				// one.
				next(w, r)
				return
			}
			r, viewer, resolved, err := s.requestViewer(r)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if !resolved || viewerSeesEveryRow(viewer) {
				next(w, r)
				return
			}
			found, sees, err := read(asof.WithoutCut(r.Context()), s.deps.Store.Pool, r, viewer)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if !found || !sees {
				// A row the caller does not see and a row nobody holds, under any spelling of
				// its value the database does not read as a row the caller sees, get one answer:
				// to a project-scoped credential's write, the project check's own refusal of a
				// row nobody holds (withinProjectScope), and to every other caller the 404.
				if projectWrite {
					if covers, scoped := s.callerProject(r); scoped {
						s.writeHandlerError(w, r, outsideProjectScopeError(covers))
						return
					}
				}
				writeError(w, r, notFound, noun+" not found")
				return
			}
			next(w, r)
		}
	}
	return next
}

// holdUntilPrivate serves next to a caller sightUntilPrivate serves, an open viewer of a
// deployment that holds no private project, and answers every other caller 403
// RESTRICTED_MEMBER naming what, the route. viewerOf reads the caller's viewer: requestViewer for
// a route of the table and the live socket, browserViewer for the document socket, which admits
// its browser credential alone. A caller that did not authenticate reaches next, whose own refusal
// it is. The two sockets stand behind it (register), since what they relay is held to no viewer
// yet.
func (s *server) holdUntilPrivate(what string, viewerOf func(*http.Request) (*http.Request, model.Viewer, bool, error), next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r, viewer, resolved, err := viewerOf(r)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if resolved && !viewerSeesEveryRow(viewer) {
			writeError(w, r, apicode.RestrictedMember, what+" does not yet hold what it answers to the projects its caller sees, "+
				"so it answers only a member who is not restricted while no project is private")
			return
		}
		next(w, r)
	}
}

// browserViewer is what the person r's browser credential signs in sees at a browser: the sign-in
// cookie, or the upgrade's IAP assertion, and nothing else r carries, which is the one credential
// the document socket admits (signInStillResolves). resolved is false for a request that signs no
// person in, which the document service refuses itself, and for a server with no store.
func (s *server) browserViewer(r *http.Request) (*http.Request, model.Viewer, bool, error) {
	if s.deps.Identity == nil || s.deps.Store == nil {
		return r, model.Viewer{}, false, nil
	}
	login, err := s.deps.Identity.Login(r)
	if err != nil {
		return r, model.Viewer{}, false, nil
	}
	viewer, err := access.Resolve(asof.WithoutCut(r.Context()), s.deps.Store.Pool, model.BrowserActor(login))
	if err != nil {
		return r, model.Viewer{}, false, err
	}
	return r, viewer, true, nil
}

// sightResolver reads the row a request's path names and whether viewer sees it: found is false
// for a row nobody holds and for a path value Postgres reads as no id.
type sightResolver func(ctx context.Context, q queryer, r *http.Request, viewer model.Viewer) (found, sees bool, err error)

// sightStatements is each kind of row a path names (sightRow), with the statement sightOf runs to
// read the one row its path value ($1) names and answer whether the viewer bound at $2 sees it, by
// the access package's clause of that kind of row: an issue's project (IssueProjectClause), a
// project (ProjectClause), a document or a conversation's file (DocumentClause), an ask or a
// comment by its issue or its document, or by the conversation of the file it is on
// (ItemOwnerClause), a message on an issue by its project and a direct message by its parties
// (MessageClause), and a check result by its issue's project and by the project of the issue its
// check belongs to, since a retraction is appended there.
var sightStatements = map[projectPath]sightRow{
	projectPathIssue: {
		value: "key", code: apicode.IssueNotFound, noun: "issue",
		statement: `select ` + access.IssueProjectClause("i.key", "$2") + ` from issues i where i.key = $1`,
	},
	projectPathProject: {
		// Trimmed as the Legion routes trim the key they read (legionProject), so no spelling a
		// handler reads as a project the caller sees is refused, and none reads a hidden one.
		value: "key", code: apicode.ProjectNotFound, noun: "project",
		statement: `select ` + access.ProjectClause("p.key", "$2") + ` from projects p where p.key = btrim($1, E' \t\n\r\f\v')`,
	},
	projectPathArtifact: {
		value: "id", kind: "artifact", code: apicode.ArtifactNotFound, noun: "document",
		statement: `select ` + access.DocumentClause("a", "$2") + ` from artifacts a where a.id = $1`,
	},
	projectPathAsk: {
		value: "id", kind: "ask", code: apicode.NotFound, noun: "ask",
		statement: `select ` + access.ItemOwnerClause("a.issue_key", "a.artifact_id", "$2") + ` from asks a where a.id = $1`,
	},
	projectPathComment: {
		value: "id", kind: "comment", code: apicode.CommentNotFound, noun: "comment",
		statement: `select ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$2") + ` from comments c where c.id = $1`,
	},
	projectPathMessage: {
		value: "id", kind: "message", code: apicode.MessageNotFound, noun: "message",
		statement: `select ` + access.MessageClause("m", "$2") + ` from messages m where m.id = $1`,
	},
	projectPathResult: {
		value: "id", code: apicode.ResultNotFound, noun: "result",
		statement: `select ` + access.IssueProjectClause("c.issue_key", "$2") +
			` and (c.check_issue_key is null or ` + access.IssueProjectClause("c.check_issue_key", "$2") + `)
			from check_results c where c.id = $1`,
	},
}

// sightRow is one kind of row a path names: the path value that names it, the kind the prefix
// layer resolves an id of it as (idRoute.Kind; empty for a row addressed by key, or of a kind the
// layer does not resolve), the 404 a route answers for one nobody holds where its ID names none,
// the noun that 404 names it by, and the statement that reads it (sightStatements).
type sightRow struct {
	value, kind string
	code        apicode.Code
	noun        string
	statement   string
}

// sightNotFound is the 404 the gate answers, for a caller that does not see every row, a sightPath
// route's row the caller does not see and a row nobody holds alike, and the noun its message names
// the row by: the code the route's ID states for an {id} it does not hold where its path's row is
// that id's (idRoute.NotFound), and otherwise the code of a missing row of that kind, which is the
// code the route answers for one (TestAHiddenRowAnswersTheCodeOfAMissingOne).
func sightNotFound(route apiRoute) (apicode.Code, string) {
	row, held := sightStatements[route.ProjectOf]
	if !held {
		return apicode.NotFound, "row"
	}
	if ids := route.IDs; ids != nil && row.kind != "" && ids.Kind == row.kind && !ids.NotFound.IsZero() {
		return ids.NotFound, row.noun
	}
	return row.code, row.noun
}

// sightOf is the resolver of the row a route's path names (ProjectOf), and whether that path names
// one at all.
func (s *server) sightOf(of projectPath) (sightResolver, bool) {
	read, held := sightStatements[of]
	if !held {
		return nil, false
	}
	return func(ctx context.Context, q queryer, r *http.Request, viewer model.Viewer) (bool, bool, error) {
		var sees bool
		if err := q.QueryRow(ctx, read.statement, r.PathValue(read.value), access.VisibilityArgument(viewer)).Scan(&sees); err != nil {
			if unaddressed(err) {
				return false, false, nil
			}
			return false, false, fmt.Errorf("read whether the caller sees what %s names: %w", r.URL.Path, err)
		}
		return true, sees, nil
	}, true
}

// sightClassRefusals names, in the table's order, every route whose sight class the gate cannot
// hold: a route that states none; a sightPath route whose path names no row; a route that answers
// a caller with no credential (authPublic) stating any class but sightDeployment, since such a
// caller sees no project; a project's write (scopeProject) stating a class that does not hold the
// row its path names, sightPath or the stricter sightUntilPrivate; and a route whose path names a
// project's row stating sightOwn or sightDeployment, which read no such row. register refuses to
// mount a table this names anything for.
func sightClassRefusals(routes []apiRoute) []string {
	var refused []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		_, addressed := sightStatements[route.ProjectOf]
		switch {
		case route.Sight == sightUnset:
			refused = append(refused, name+": no sight class (its declaration's Sight)")
		case route.Sight == sightPath && !addressed:
			refused = append(refused, name+": classed sightPath, and its path names no row whose sight is read (ProjectOf)")
		case route.Auth == authPublic && route.Sight != sightDeployment:
			refused = append(refused, name+": a public route answers a caller with no credential, which sees no project's row, and states "+
				route.Sight.String()+", where sightDeployment is the one class it may state")
		case route.Method != http.MethodGet && route.Scope == scopeProject && route.Sight != sightPath && route.Sight != sightUntilPrivate:
			refused = append(refused, name+": a project's write states "+route.Sight.String()+
				", which does not hold the row its path names to its caller (sightPath)")
		case addressed && (route.Sight == sightOwn || route.Sight == sightDeployment):
			refused = append(refused, name+": its path names a project's row, which no "+route.Sight.String()+" route reads")
		}
	}
	return refused
}
