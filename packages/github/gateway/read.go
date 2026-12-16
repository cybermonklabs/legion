package gateway

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/githubwire/gatewaywire"
	"github.com/sjawhar/legion/github/gateway/rules"
	"github.com/sjawhar/legion/github/gateway/tokens"
)

// apiHost is the host every key of this gateway is made under: it serves GitHub's REST API alone.
const apiHost = string(rules.HostAPI)

// uploadsHost takes only uploads, which are writes, so a read for it is a mistake of its sender.
const uploadsHost = "uploads.github.com"

// query is one delegated read as far as the gateway has decided it.
type query struct {
	read      Read
	method    string
	delegated delegated
	// held is the grant's permissions cut to its installation's, which an answer's accepted
	// permissions are checked against.
	held     map[string]string
	decision rules.Decision
	// repository is the lowercase "owner/name" the read is of, "" for a read of no repository.
	repository string
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	who, refused := s.identify(ctx, r)
	if refused != nil {
		s.refuse(w, r, &who, nil, *refused)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		s.refuse(w, r, &who, nil, refusal{gatewaywire.RefusalMethodNotServed, "the gateway serves GET and HEAD alone"})
		return
	}
	if host, _, err := net.SplitHostPort(r.Host); (err == nil && strings.EqualFold(host, uploadsHost)) || strings.EqualFold(r.Host, uploadsHost) {
		s.refuse(w, r, &who, nil, refusal{gatewaywire.RefusalPathRefused, "the gateway serves GitHub's REST API alone, not " + uploadsHost})
		return
	}
	q, early, refused := s.decide(ctx, r, who)
	switch {
	case refused != nil:
		s.refuse(w, r, &who, q, *refused)
	case early != nil:
		s.write(w, r, q, *early, nil)
	default:
		s.answer(w, r, q)
	}
}

// decide classifies a read, finds its installation, resolves a repository named by id, and
// authorizes it. early is GitHub's answer to the gateway's read of a repository id, when that
// answer is a refusal, which the read itself would get too.
func (s *Server) decide(ctx context.Context, r *http.Request, who delegated) (q *query, early *fetched, refused *refusal) {
	d := &who.delegation
	accept := rules.CanonicalAccept(strings.Join(r.Header.Values("Accept"), ", "))
	version := rules.CanonicalAPIVersion(r.Header.Get("X-GitHub-Api-Version"))
	canonical, err := canonicalQuery(r.URL.RawQuery)
	if err != nil {
		return nil, nil, &refusal{gatewaywire.RefusalPathRefused, "the query does not parse: " + err.Error()}
	}
	path := r.URL.EscapedPath()
	route, err := rules.Classify(rules.Request{Host: rules.HostAPI, Method: r.Method, RawPath: path, Query: canonical, Accept: accept, APIVersion: version})
	if err != nil {
		return nil, nil, &refusal{gatewaywire.RefusalPathRefused, err.Error()}
	}
	installation, err := s.cfg.Tokens.Installation(ctx, d.Account)
	switch {
	case errors.Is(err, tokens.ErrUnknownInstallation):
		return nil, nil, &refusal{gatewaywire.RefusalUnknownInstallation, "the App has no installation on " + d.Account}
	case err != nil:
		s.log.Warn("github gateway: the installation listing failed", "account", d.Account, "err", err)
		return nil, nil, &refusal{gatewaywire.RefusalUpstreamUnreachable, "the gateway could not read the App's installations from GitHub"}
	}
	q = &query{
		read: Read{
			Caller:       rules.Caller{Kind: rules.CallerDelegated, Name: who.caller.Name(), Delegation: d},
			Route:        route,
			Installation: installation.ID,
			Account:      installation.Account,
			Path:         path,
			Query:        canonical,
			Accept:       accept,
			APIVersion:   version,
		},
		method:    r.Method,
		delegated: who,
		held:      held(d.Permissions, installation.Permissions),
	}
	byID := route.Kind == rules.RouteRepoByID
	if byID {
		name, early, refused := s.repositoryName(ctx, q, route.RepoID)
		if refused != nil || early != nil {
			return q, early, refused
		}
		owner, repo, _ := strings.Cut(name, "/")
		route.Kind, route.Owner, route.Repo = rules.RouteRepo, owner, repo
		q.read.Route = route
	}
	if route.Kind == rules.RouteRepo {
		q.repository = route.Owner + "/" + route.Repo
	}
	q.decision = rules.Authorize(q.read.Caller, route, s.cfg.Tokens.Installations())
	switch {
	case q.decision.Allow:
		return q, nil, nil
	case byID:
		// The name came from the gateway's own read, which the caller may not have been allowed.
		return q, nil, &refusal{q.decision.Code, "the grant may not read repository " + strconv.FormatInt(route.RepoID, 10)}
	}
	return q, nil, &refusal{q.decision.Code, q.decision.Reason}
}

// answer answers an authorized read from the first source that holds an answer the caller may
// have: the extra sources, then a kept immutable answer, then GitHub, asked once for every
// identical read under way and revalidated with the token's validator where one is kept.
func (s *Server) answer(w http.ResponseWriter, r *http.Request, q *query) {
	ctx := r.Context()
	for _, source := range s.extra {
		a, ok, err := source.Answer(ctx, &q.read)
		if err != nil {
			s.log.Warn("github gateway: a source failed", "source", source.Name(), "err", err)
			continue
		}
		if !ok || (q.decision.CheckAccepted && !servable(a.Accepted, q.held, true)) {
			continue
		}
		s.write(w, r, q, fetched{status: a.Status, header: storedHeader(liveHeader(a.Header)), body: a.Body, accepted: a.Accepted, source: source.Name()}, nil)
		return
	}
	if q.read.Route.Immutable == rules.ImmutableAlways {
		if kept, ok := s.fromImmutable(ctx, q); ok {
			s.write(w, r, q, kept, nil)
			return
		}
	}
	got, stream, done, err := s.fetchMerged(ctx, q)
	defer done()
	if err != nil {
		s.log.Warn("github gateway: GitHub unreachable", "path", q.read.Path, "err", err)
		s.refuse(w, r, &q.delegated, q, refusal{gatewaywire.RefusalUpstreamUnreachable, "the gateway could not reach GitHub"})
		return
	}
	if refused := authorizeAnswer(q, got); refused != nil {
		s.refuse(w, r, &q.delegated, q, *refused)
		return
	}
	s.write(w, r, q, got, stream)
}

// authorizeAnswer checks an answer GitHub made on the installation token against the permissions
// GitHub accepted it under, which the token held and the grant may not. A refusal of GitHub's
// carries none of what was asked for, so it passes unchecked.
func authorizeAnswer(q *query, got fetched) *refusal {
	if q.decision.Token != rules.TokenInstallation || !q.decision.CheckAccepted || got.status >= http.StatusBadRequest {
		return nil
	}
	if got.accepted == "" {
		return &refusal{gatewaywire.RefusalPermissionsUnknown, "GitHub named no permissions for this answer, and the grant holds fewer than the installation"}
	}
	if !servable(got.accepted, q.held, true) {
		return &refusal{gatewaywire.RefusalPermissionNotHeld, "the grant does not hold the permissions GitHub accepted this answer under: " + got.accepted}
	}
	return nil
}

// servable reports whether held meets accepted, GitHub's X-Accepted-GitHub-Permissions. An answer
// that names none is servable only to a caller unchecked, one holding every permission its
// installation holds.
func servable(accepted string, held map[string]string, checked bool) bool {
	if accepted == "" {
		return !checked
	}
	parsed, err := rules.ParseAccepted(accepted)
	return err == nil && rules.Satisfies(held, parsed)
}

// canonicalQuery orders a query's keys, keeping each key's values in their order, so that two
// spellings of one read share a key.
func canonicalQuery(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return "", err
	}
	return values.Encode(), nil
}
