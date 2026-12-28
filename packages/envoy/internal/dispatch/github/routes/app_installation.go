package routes

import (
	"context"
	"errors"
	"net/http"

	ops "github.com/sjawhar/envoy/dispatchops/github"
	wire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/reponame"
)

func (h *Handlers) getAppInstallation(ctx context.Context, in *ops.AppInstallationInput) (*ops.AppInstallationOutput, error) {
	answer, err := h.appInstallation(ctx, in.Path("owner"), in.Path("repo"))
	if err != nil {
		return nil, err
	}
	return &ops.AppInstallationOutput{Body: answer}, nil
}

// FrozenAppInstallation serves the read at its /api/v1 path of its own, which has no operation.
func (h *Handlers) FrozenAppInstallation(w http.ResponseWriter, r *http.Request) {
	answer, err := h.appInstallation(r.Context(), r.PathValue("owner"), r.PathValue("repo"))
	if err != nil {
		routing.WriteError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (h *Handlers) appInstallation(ctx context.Context, owner, repo string) (wire.AppInstallationResponse, error) {
	owner, name, err := reponame.Path(owner, repo)
	if err != nil {
		return wire.AppInstallationResponse{}, routing.Errorf(apicode.InvalidRepository, "%v", err)
	}
	installed, err := h.deps.App.Installed(ctx, owner, name)
	switch {
	case errors.Is(err, githubapp.ErrNoAppKey):
		return wire.AppInstallationResponse{}, routing.Errorf(apicode.GitHubAppUnconfigured, "%v", err)
	case errors.Is(err, githubapp.ErrInstallationSuspended):
		return wire.AppInstallationResponse{Installed: false}, nil
	case err != nil:
		return wire.AppInstallationResponse{}, routing.Errorf(apicode.GitHubUnreadable,
			"read the GitHub App's installation on %s/%s: %s", owner, name, githubapp.Reason(err))
	}
	return wire.AppInstallationResponse{Installed: installed}, nil
}
