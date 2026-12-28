package routes

import (
	"context"
	"fmt"
	"net/http"
	"strconv"

	ops "github.com/sjawhar/envoy/dispatchops/github"
	wire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (h *Handlers) readAging(r *http.Request) (any, error) {
	var input wire.GithubAgeInput
	err := h.deps.ReadHookBody(r, &input)
	return input, err
}

func (h *Handlers) ageState(ctx context.Context, in *ops.AgeStateInput) (*ops.AgeStateOutput, error) {
	input, err := in.ReadInput()
	if err != nil {
		return nil, err
	}
	aging := github.Aging(input.(wire.GithubAgeInput))
	if !aging.Complete() {
		return nil, routing.Errorf(apicode.InvalidBody, "supply the kind and its repository, user, person and time fields")
	}
	pool, err := h.pool()
	if err != nil {
		return nil, err
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin transaction: %w", err)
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
		return nil, routing.Errorf(apicode.NothingToAge, "no matching durable GitHub state exists")
	}
	return &ops.AgeStateOutput{}, nil
}

func readAuthorityQuery(r *http.Request) (any, error) {
	query := r.URL.Query()
	return wire.GithubAuthorityQuery{
		Kind: query.Get("kind"), Repository: query.Get("repository"), GitHubUserID: query.Get("github_user_id"),
	}, nil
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
	query := input.(wire.GithubAuthorityQuery)
	if query.Repository == "" {
		return nil, routing.Errorf(apicode.InvalidQuery, "repository is required")
	}
	var userID int64
	switch query.Kind {
	case "generation", "visibility":
	case "proof":
		userID, err = strconv.ParseInt(query.GitHubUserID, 10, 64)
		if err != nil || userID <= 0 {
			return nil, routing.Errorf(apicode.InvalidQuery, "github_user_id must be a positive decimal id")
		}
	default:
		return nil, routing.Errorf(apicode.InvalidQuery, "kind must be visibility, proof or generation")
	}
	authority, found, err := github.AuthorityForTest(ctx, pool, query.Kind, query.Repository, userID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, routing.Errorf(apicode.NotFound, "no matching durable GitHub authority exists")
	}
	if query.Kind == "generation" {
		return &ops.ReadAuthorityOutput{Body: wire.GithubAuthorityAnswer{Generation: &authority.Generation}}, nil
	}
	ms := authority.ValidatedAt.UnixMilli()
	return &ops.ReadAuthorityOutput{Body: wire.GithubAuthorityAnswer{ValidatedAtMS: &ms}}, nil
}
