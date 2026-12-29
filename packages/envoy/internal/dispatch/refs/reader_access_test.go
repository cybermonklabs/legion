package refs

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func recordedReader(t testing.TB, q store.Queryer, who model.Actor) model.Actor {
	t.Helper()
	viewer, err := access.RecordedViewer(context.Background(), q, who)
	if err != nil {
		t.Fatalf("resolve what %s %q sees: %v", who.Kind, who.ID, err)
	}
	who.Viewer = &viewer
	return who
}

func TestAReaderBindsItsAccessOnlyWhereItHidesARow(t *testing.T) {
	t.Parallel()
	if argument, err := readerAccess(model.Actor{Kind: "user", ID: "alice"}); !errors.Is(err, ErrNoViewer) || argument != nil {
		t.Errorf("an actor with no viewer reads with the argument %s and the error %v, want no argument and ErrNoViewer", argument, err)
	}
	for _, test := range []struct {
		name   string
		viewer model.Viewer
	}{
		{"the server", *model.ServerViewer},
		{"an open viewer while no project is private", model.Viewer{Open: true}},
		{"a person no people row holds, while no project is private", model.Viewer{Person: "dana@example.com", Open: true, Sees: nil}},
	} {
		viewer := test.viewer
		if argument, err := readerAccess(model.Actor{Kind: "user", ID: "alice", Viewer: &viewer}); err != nil || argument != nil {
			t.Errorf("%s reads with the argument %s and the error %v, want neither: it sees every row", test.name, argument, err)
		}
	}
	for _, test := range []struct {
		name   string
		viewer model.Viewer
	}{
		{"an open viewer while a project is private", model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"PUB"}}},
		{"a restricted member", model.Viewer{Restricted: true, Sees: []string{"PUB"}}},
	} {
		viewer := test.viewer
		argument, err := readerAccess(model.Actor{Kind: "user", ID: "alice", Viewer: &viewer})
		if want := access.VisibilityArgument(viewer); err != nil || !bytes.Equal(argument, want) {
			t.Errorf("%s reads with the argument %s and the error %v, want the argument %s: it may not see every row", test.name, argument, err, want)
		}
	}
}
