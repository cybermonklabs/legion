package dispatchcli

import (
	"cmp"
	"context"

	"github.com/sjawhar/envoy/dispatchwire/issues"
)

// Actor returns the session and origin recorded in a Dispatch request body.
func Actor(ctx context.Context, x Exec) (*issues.Actor, error) {
	origin, err := x.Origin(ctx)
	if err != nil {
		return nil, err
	}
	return &issues.Actor{
		Kind: "session", ID: cmp.Or(origin.SessionID, "unknown"),
		Origin: &issues.ActorOrigin{
			Host: origin.Host, Machine: origin.Machine, Cwd: origin.Cwd, Tmux: origin.Tmux,
			Pane: origin.Pane, SessionTitle: origin.SessionTitle,
		},
	}, nil
}
