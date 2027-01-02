package routes

import (
	"context"
	"strconv"

	ops "github.com/sjawhar/envoy/dispatchops/github"
	wire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (h *Handlers) getAccount(ctx context.Context, in *ops.AccountInput) (*ops.AccountOutput, error) {
	return h.account(in.Callers(), func(principal auth.Principal) (github.Connection, error) {
		return h.deps.Connections.Account(ctx, principal)
	})
}

func (h *Handlers) disconnectAccount(ctx context.Context, in *ops.AccountInput) (*ops.AccountOutput, error) {
	return h.account(in.Callers(), func(principal auth.Principal) (github.Connection, error) {
		var provider github.Provider
		if h.deps.OAuth != nil {
			provider = h.deps.OAuth
		}
		return h.deps.Connections.Unlink(ctx, principal, provider)
	})
}

func (h *Handlers) account(callers routing.Callers, connectionOf func(auth.Principal) (github.Connection, error)) (*ops.AccountOutput, error) {
	caller, _, err := callers.Admitted()
	if err != nil {
		return nil, err
	}
	principal, verified, served, err := callers.Principal(caller.(model.Actor).ID)
	if !served {
		return nil, apicode.Refuse(apicode.BrowserSignInRequired,
			"a GitHub account is linked to a person's verified browser sign-in, and this request's credential is no verified browser sign-in")
	}
	if err != nil {
		return nil, err
	}
	if !verified {
		return nil, apicode.Refuse(apicode.BrowserSignInRequired,
			"this browser's sign-in names no verified account: sign in again to link or read a GitHub account")
	}
	status := wire.GitHubAccountStatus{State: github.Unlinked, ConnectionGeneration: "0"}
	if h.deps.Connections != nil {
		connection, err := connectionOf(principal.(auth.Principal))
		if err != nil {
			return nil, err
		}
		status.State = connection.State
		status.ConnectionGeneration = strconv.FormatInt(connection.ConnectionGeneration, 10)
		if connection.State != github.Unlinked {
			id := strconv.FormatInt(connection.GitHubUserID, 10)
			status.GitHubUserID, status.GitHubLogin = &id, &connection.Login
		}
	}
	return &ops.AccountOutput{Body: status}, nil
}
