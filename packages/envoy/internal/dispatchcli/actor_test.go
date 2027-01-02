package dispatchcli

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/issues"
)

type actorExec struct {
	Exec
	from Origin
	err  error
}

func (a actorExec) Origin(context.Context) (Origin, error) { return a.from, a.err }

func TestActorUsesHostSessionAndOrigin(t *testing.T) {
	origin := Origin{Host: "omp", Machine: "example-host", Cwd: "/work/repo", Tmux: "main:0.2", Pane: "%4", SessionID: "765740dd-711b-47bd-bd55-562839e2dd7b", SessionTitle: "Run checks"}
	want := &issues.Actor{Kind: "session", ID: "765740dd-711b-47bd-bd55-562839e2dd7b", Origin: &issues.ActorOrigin{
		Host: "omp", Machine: "example-host", Cwd: "/work/repo", Tmux: "main:0.2", Pane: "%4", SessionTitle: "Run checks",
	}}
	got, err := Actor(t.Context(), actorExec{from: origin})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Actor = %#v, %v. Want %#v", got, err, want)
	}
	got, err = Actor(t.Context(), actorExec{from: Origin{Cwd: "/work/repo"}})
	if err != nil || got == nil || got.ID != "unknown" {
		t.Errorf("Unnamed actor = %#v, %v", got, err)
	}
	unavailable := errors.New("origin unavailable")
	if got, err := Actor(t.Context(), actorExec{err: unavailable}); got != nil || !errors.Is(err, unavailable) {
		t.Errorf("Actor with failed origin = %#v, %v", got, err)
	}
}
