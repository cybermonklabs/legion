package routes

import (
	"context"
	"errors"

	ops "github.com/sjawhar/envoy/dispatchops/github"
	wire "github.com/sjawhar/envoy/dispatchwire/github"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/reponame"
)

func (h *Handlers) getAppInstallation(ctx context.Context, in *ops.AppInstallationInput) (*ops.AppInstallationOutput, error) {
	owner, name, err := reponame.Path(in.Path("owner"), in.Path("repo"))
	if err != nil {
		return nil, apicode.Refuse(apicode.InvalidRepository, "%v", err)
	}
	installed, err := h.deps.App.Installed(ctx, owner, name)
	switch {
	case errors.Is(err, githubapp.ErrNoAppKey):
		return nil, apicode.Refuse(apicode.GitHubAppUnconfigured, "%s", err.Error())
	case errors.Is(err, githubapp.ErrInstallationSuspended):
		installed = false
	case err != nil:
		unreadable := apicode.GitHubUnreadable
		h.log().WarnContext(ctx, "dispatch: GitHub could not be read for the App's installation on a repository",
			append([]any{"repository", owner + "/" + name, "code", unreadable.Name(), "status", unreadable.Status(), "operation", h.deps.RouteName(ctx)},
				apirefusal.LogFields(err)...)...)
		return nil, apicode.Refuse(unreadable, "GitHub could not be read for the GitHub App installation on %s/%s", owner, name)
	}
	return &ops.AppInstallationOutput{Body: wire.AppInstallationResponse{Installed: installed}}, nil
}
