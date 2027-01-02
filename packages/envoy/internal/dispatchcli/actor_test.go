package dispatchcli

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire/issues"
)

type actorExec struct {
	Exec
	from Origin
	err  error
	dry  bool
}

func (a actorExec) Origin(context.Context) (Origin, error) { return a.from, a.err }
func (a actorExec) DryRun() bool                           { return a.dry }

func TestActorUsesHostSessionAndOrigin(t *testing.T) {
	origin := Origin{Host: "omp", Machine: "example-host", Cwd: "/work/repo", Tmux: "main:0.2", Pane: "%4", SessionID: "765740dd-711b-47bd-bd55-562839e2dd7b", SessionTitle: "Run checks"}
	want := &issues.Actor{Kind: "session", ID: "765740dd-711b-47bd-bd55-562839e2dd7b", Origin: &issues.ActorOrigin{
		Host: "omp", Machine: "example-host", Cwd: "/work/repo", Tmux: "main:0.2", Pane: "%4", SessionTitle: "Run checks",
	}}
	got, err := Actor(t.Context(), actorExec{from: origin})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Actor = %#v, %v. Want %#v", got, err, want)
	}
	unavailable := errors.New("origin unavailable")
	if got, err := Actor(t.Context(), actorExec{err: unavailable}); got != nil || !errors.Is(err, unavailable) {
		t.Errorf("Actor with failed origin = %#v, %v", got, err)
	}
}

func TestActorNamesNoSessionItDoesNotHave(t *testing.T) {
	got, err := Actor(t.Context(), actorExec{from: Origin{Cwd: "/work/repo"}})
	var refusal *clikit.CommandError
	if got != nil || !errors.As(err, &refusal) || refusal.Exit != clikit.BadUsage || !reflect.DeepEqual(refusal.Problem.Problems,
		[]string{"DISPATCH_SESSION_ID names no session. With no host, a write acts as the session DISPATCH_SESSION_ID names."}) {
		t.Errorf("Actor with no session = %#v, %v; want the refusal of a write with no session", got, err)
	}
	got, err = Actor(t.Context(), actorExec{from: Origin{Cwd: "/work/repo"}, dry: true})
	if err != nil || got == nil || got.ID != "" {
		t.Errorf("Dry-run actor with no session = %#v, %v; want one that names no session", got, err)
	}
}
