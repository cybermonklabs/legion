package gateway

import (
	"context"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/githubwire/gatewaywire"
	"github.com/sjawhar/legion/github/gateway/immutable"
)

// fromImmutable is the kept answer of an immutable read, when the caller may have it: its
// repository is of the grant's account and in the grant's scope, and the grant holds the
// permissions GitHub accepted it under. A kept answer is shared by every installation and token, so
// this check is the only one between it and the caller; a read that fails it goes to GitHub.
func (s *Server) fromImmutable(ctx context.Context, q *query) (fetched, bool) {
	key := immutable.KeyOf(apiHost, q.read.Path, q.read.Query, q.read.Accept, q.read.APIVersion)
	meta, body, ok, err := s.cfg.Immutable.Get(ctx, key)
	if err != nil {
		s.log.Warn("github gateway: a kept immutable answer could not be read", "path", q.read.Path, "err", err)
		return fetched{}, false
	}
	if !ok || meta.Status != http.StatusOK {
		return fetched{}, false
	}
	if !inScope(q.delegated.delegation, meta.Repository) || !servable(meta.Accepted, q.held, q.decision.CheckAccepted) {
		return fetched{}, false
	}
	return fetched{status: meta.Status, header: meta.Header, body: body, accepted: meta.Accepted, source: gatewaywire.SourceImmutable, repository: meta.Repository}, true
}

// inScope reports whether repository, "owner/name", is of the delegation's account and in its
// scope.
func inScope(d gatewaywire.Delegation, repository string) bool {
	owner, _, ok := strings.Cut(repository, "/")
	if !ok || !strings.EqualFold(owner, d.Account) {
		return false
	}
	if d.Repositories == nil {
		return true
	}
	for _, scoped := range d.Repositories {
		if strings.EqualFold(scoped, repository) {
			return true
		}
	}
	return false
}
