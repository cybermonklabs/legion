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
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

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

// canNameARow reports whether value, a path value, has the shape of a row of of's kind: an issue
// key, a project key, or a uuid.
func canNameARow(value string, of projectPath) bool {
	switch of {
	case projectPathIssue:
		return issueKeyPattern.MatchString(value)
	case projectPathProject:
		return projectKeyPattern.MatchString(value)
	}
	_, err := uuid.Parse(value)
	return err == nil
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
// write it runs inside the login, sign-in, session and project checks, so a write to a row the
// caller does not see is answered as the same write to a row nobody holds: a project-scoped
// credential's 403 PROJECT_SCOPE where the project check answers one, and the route's 404
// otherwise.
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
		value := sightStatements[route.ProjectOf].value
		bearerOnly := route.Auth == authBearer
		return func(w http.ResponseWriter, r *http.Request) {
			if presented, _ := s.credentialOf(r); bearerOnly && presented == credentialSignIn || !canNameARow(r.PathValue(value), route.ProjectOf) {
				// A route that admits a bearer alone refuses a browser whatever row its path
				// names, and a value of no row's shape names none, so the gate answers neither
				// with a row's sight: a refusal of its own would tell a hidden row from a missing
				// one, and a read would reach the database before the route's own check of the
				// value.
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
			if found && !sees {
				answerAsMissing(w, r, value, route.ProjectOf, next)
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
// for a row nobody holds and for a path value Postgres reads as no id, whose answer is the
// handler's.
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
		value:     "key",
		statement: `select ` + access.IssueProjectClause("i.key", "$2") + ` from issues i where i.key = $1`,
	},
	projectPathProject: {
		value:     "key",
		statement: `select ` + access.ProjectClause("p.key", "$2") + ` from projects p where p.key = $1`,
	},
	projectPathArtifact: {
		value: "id", kind: "artifact",
		statement: `select ` + access.DocumentClause("a", "$2") + ` from artifacts a where a.id = $1`,
	},
	projectPathAsk: {
		value: "id", kind: "ask",
		statement: `select ` + access.ItemOwnerClause("a.issue_key", "a.artifact_id", "$2") + ` from asks a where a.id = $1`,
	},
	projectPathComment: {
		value: "id", kind: "comment",
		statement: `select ` + access.ItemOwnerClause("c.issue_key", "c.artifact_id", "$2") + ` from comments c where c.id = $1`,
	},
	projectPathMessage: {
		value: "id", kind: "message",
		statement: `select ` + access.MessageClause("m", "$2") + ` from messages m where m.id = $1`,
	},
	projectPathResult: {
		value: "id",
		statement: `select ` + access.IssueProjectClause("c.issue_key", "$2") +
			` and (c.check_issue_key is null or ` + access.IssueProjectClause("c.check_issue_key", "$2") + `)
			from check_results c where c.id = $1`,
	},
}

// sightRow is one kind of row a path names: the path value that names it, the kind the prefix
// layer resolves an id of it as (idRoute.Kind; empty for a row addressed by key, or of a kind the
// layer does not resolve), and the statement that reads it (sightStatements).
type sightRow struct {
	value, kind string
	statement   string
}

// answerAsMissing answers r, whose path value names a row the caller does not see, with the
// answer next gives the same request naming, in that value's place, a row nobody holds
// (missingValue), the substitute written back as the value r named wherever the answer echoes it.
// So the caller meets, byte for byte, the answer of a row that does not exist: the route's own
// status, code and words, which differ from route to route. The substitute is derived from the
// value, so a request sent again, an idempotency key's retry among them, names the same one.
func answerAsMissing(w http.ResponseWriter, r *http.Request, value string, of projectPath, next http.HandlerFunc) {
	held := r.PathValue(value)
	missing := missingValue(held, of)
	substituted := r.Clone(r.Context())
	substituted.SetPathValue(value, missing)
	substituted.URL.Path = strings.Replace(r.URL.Path, held, missing, 1)
	substituted.URL.RawPath = ""
	answer := &missingAnswer{header: http.Header{}}
	next(answer, substituted)
	for name, values := range answer.header {
		if name != "Content-Length" {
			w.Header()[name] = values
		}
	}
	status := answer.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	_, _ = w.Write(bytes.ReplaceAll(answer.body.Bytes(), []byte(missing), []byte(held)))
}

// missingValue is a value of held's shape that no row holds, derived from held alone: an issue
// key of held's project numbered past any issue a project files, a project key no project is
// given, and for an id the name-based uuid of held.
func missingValue(held string, of projectPath) string {
	digest := sha256.Sum256([]byte("sight-missing:" + held))
	switch of {
	case projectPathIssue:
		project, _, _ := strings.Cut(held, "-")
		return fmt.Sprintf("%s-%d", project, 1_000_000_000+binary.BigEndian.Uint32(digest[:4])%1_000_000_000)
	case projectPathProject:
		return "Z" + strings.ToUpper(strconv.FormatUint(binary.BigEndian.Uint64(digest[:8]), 36))[:9]
	}
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("sight-missing:"+held)).String()
}

// missingAnswer holds next's whole answer to the substituted request, so answerAsMissing writes
// it back with the value r named.
type missingAnswer struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (a *missingAnswer) Header() http.Header { return a.header }

func (a *missingAnswer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
}

func (a *missingAnswer) Write(p []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	return a.body.Write(p)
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
