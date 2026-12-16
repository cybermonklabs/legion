package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/githubwire/gatewaywire"
	"github.com/sjawhar/legion/github/gateway/rules"
)

// repositoryNames holds each repository id's name in this replica, so a page by id costs no
// database read. It forgets every name when it holds maxNames, which costs one read per id again.
type repositoryNames struct {
	mu   sync.Mutex
	byID map[int64]string
}

const maxNames = 1 << 16

func (n *repositoryNames) get(id int64) (string, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	name, ok := n.byID[id]
	return name, ok
}

func (n *repositoryNames) put(id int64, name string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.byID == nil || len(n.byID) >= maxNames {
		n.byID = map[int64]string{}
	}
	n.byID[id] = name
}

// repositoryName is the lowercase "owner/name" of repository id, which a read of
// /repositories/{id}/... is scoped by: from memory, else from the gateway's database, else from the
// gateway's own read of GET /repositories/{id} on q's installation token. early is GitHub's refusal
// of that read, which q's read would get too.
func (s *Server) repositoryName(ctx context.Context, q *query, id int64) (name string, early *fetched, refused *refusal) {
	if name, ok := s.names.get(id); ok {
		return name, nil, nil
	}
	if s.cfg.Pool != nil {
		err := s.cfg.Pool.QueryRow(ctx, `select full_name from gateway.repositories where repository_id = $1`, id).Scan(&name)
		switch {
		case err == nil:
			s.names.put(id, name)
			return name, nil, nil
		case !errors.Is(err, pgx.ErrNoRows):
			s.log.Warn("github gateway: a repository name could not be read", "repository_id", id, "err", err)
		}
	}
	path := "/repositories/" + strconv.FormatInt(id, 10)
	accept, version := rules.CanonicalAccept(""), rules.CanonicalAPIVersion("")
	route, err := rules.Classify(rules.Request{Host: rules.HostAPI, Method: http.MethodGet, RawPath: path, Accept: accept, APIVersion: version})
	if err != nil {
		return "", nil, &refusal{gatewaywire.RefusalPathRefused, err.Error()}
	}
	lookup := &query{
		read:      Read{Caller: q.read.Caller, Route: route, Installation: q.read.Installation, Account: q.read.Account, Path: path, Accept: accept, APIVersion: version},
		method:    http.MethodGet,
		delegated: q.delegated,
		held:      q.held,
		decision:  rules.Decision{Allow: true, Account: q.read.Account, Token: rules.TokenInstallation},
	}
	got, stream, done, err := s.fetchMerged(ctx, lookup)
	defer done()
	switch {
	case err != nil:
		s.log.Warn("github gateway: GitHub unreachable", "path", path, "err", err)
		return "", nil, &refusal{gatewaywire.RefusalUpstreamUnreachable, "the gateway could not reach GitHub"}
	case got.status >= http.StatusBadRequest && stream == nil:
		return "", &got, nil
	case got.status != http.StatusOK || stream != nil:
		return "", nil, &refusal{gatewaywire.RefusalUpstreamUnreachable, "GitHub's answer for repository " + strconv.FormatInt(id, 10) + " names no repository"}
	}
	var repository struct {
		FullName string `json:"full_name"`
	}
	if err := json.Unmarshal(got.body, &repository); err != nil || strings.Count(repository.FullName, "/") != 1 {
		return "", nil, &refusal{gatewaywire.RefusalUpstreamUnreachable, "GitHub's answer for repository " + strconv.FormatInt(id, 10) + " names no repository"}
	}
	name = strings.ToLower(repository.FullName)
	if s.cfg.Pool != nil {
		if _, err := s.cfg.Pool.Exec(ctx, `insert into gateway.repositories (repository_id, full_name) values ($1, $2)
			on conflict (repository_id) do update set full_name = excluded.full_name, read_at = now()`, id, name); err != nil {
			s.log.Warn("github gateway: a repository name could not be kept", "repository_id", id, "err", err)
		}
	}
	s.names.put(id, name)
	return name, nil, nil
}
