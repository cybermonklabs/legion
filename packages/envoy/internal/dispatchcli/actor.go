package dispatchcli

import (
	"context"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/issues"
)

// Actor returns the session and origin recorded in a Dispatch request body. A call with no session
// is refused with exit 2, as a write with no session to act as, except in a dry run, which sends
// nothing: there the actor names no session.
func Actor(ctx context.Context, x Exec) (*issues.Actor, error) {
	origin, err := x.Origin(ctx)
	if err != nil {
		return nil, err
	}
	if origin.SessionID == "" && !x.DryRun() {
		return nil, clikit.Usage(noNamedSession)
	}
	return &issues.Actor{
		Kind: "session", ID: origin.SessionID,
		Origin: &issues.ActorOrigin{
			Host: origin.Host, Machine: origin.Machine, Cwd: origin.Cwd, Tmux: origin.Tmux,
			Pane: origin.Pane, SessionTitle: origin.SessionTitle,
		},
	}, nil
}
