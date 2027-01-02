//go:build testhooks

package routes

import (
	"context"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"

	ops "github.com/sjawhar/envoy/dispatchops/github"
	wire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// HookDeps is what the server gives the test hooks. ReadBody reads the JSON body of r into value, and
// refuses a member that value does not declare. Begin opens a transaction as each write of the server
// does.
type HookDeps struct {
	ReadBody func(r *http.Request, value any) error
	Begin    func(ctx context.Context) (pgx.Tx, error)
}

func (h *Handlers) testHookBindings() []routing.Binding {
	hooks := routing.Hooks{}
	return []routing.Binding{
		routing.BindDecoded(ops.AgeState, h.ageState, hooks).WithInputReader(h.readAging),
		routing.BindDecoded(ops.ReadAuthority, h.readAuthority, hooks).WithInputReader(readAuthorityQuery),
	}
}

func (h *Handlers) readAging(r *http.Request) (any, error) {
	var input wire.GithubAgeInput
	err := h.deps.Hooks.ReadBody(r, &input)
	return input, err
}

func (h *Handlers) ageState(ctx context.Context, in *ops.AgeStateInput) (*ops.AgeStateOutput, error) {
	input, err := in.ReadInput()
	if err != nil {
		return nil, err
	}
	aging := github.Aging(input.(wire.GithubAgeInput))
	if !aging.Complete() {
		return nil, apicode.Refuse(apicode.InvalidBody, "supply the kind and its repository, user, person and time fields")
	}
	tx, err := h.deps.Hooks.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	aged, err := github.AgeForTest(ctx, tx, aging)
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		return nil, err
	}
	if !aged {
		return nil, apicode.Refuse(apicode.NothingToAge, "no matching durable GitHub state exists")
	}
	return &ops.AgeStateOutput{}, nil
}

func readAuthorityQuery(r *http.Request) (any, error) {
	query := r.URL.Query()
	return ops.AuthorityQuery{Kind: query.Get("kind"), Repository: query.Get("repository"), GitHubUserID: query.Get("github_user_id")}, nil
}

func (h *Handlers) readAuthority(ctx context.Context, in *ops.ReadAuthorityInput) (*ops.ReadAuthorityOutput, error) {
	pool, err := h.pool()
	if err != nil {
		return nil, err
	}
	input, err := in.ReadInput()
	if err != nil {
		return nil, err
	}
	query := input.(ops.AuthorityQuery)
	if query.Repository == "" {
		return nil, apicode.Refuse(apicode.InvalidQuery, "repository is required")
	}
	var userID int64
	switch query.Kind {
	case "generation", "visibility":
	case "proof":
		userID, err = strconv.ParseInt(query.GitHubUserID, 10, 64)
		if err != nil || userID <= 0 {
			return nil, apicode.Refuse(apicode.InvalidQuery, "github_user_id must be a positive decimal id")
		}
	default:
		return nil, apicode.Refuse(apicode.InvalidQuery, "kind must be visibility, proof or generation")
	}
	authority, found, err := github.AuthorityForTest(ctx, pool, query.Kind, query.Repository, userID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, apicode.Refuse(apicode.NotFound, "no matching durable GitHub authority exists")
	}
	if query.Kind == "generation" {
		return &ops.ReadAuthorityOutput{Body: wire.GithubAuthorityAnswer{Generation: &authority.Generation}}, nil
	}
	ms := authority.ValidatedAt.UnixMilli()
	return &ops.ReadAuthorityOutput{Body: wire.GithubAuthorityAnswer{ValidatedAtMS: &ms}}, nil
}

type snippetTestHooks struct {
	lost     func(key string)
	compared func()
}

func (h *snippetTestHooks) beforeClaimWait(key string) {
	if h.lost != nil {
		h.lost(key)
	}
}

func (h *snippetTestHooks) afterCompare() {
	if h.compared != nil {
		h.compared()
	}
}
