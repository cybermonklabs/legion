package mergenews

import (
	"log/slog"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/listener/mergenewstest"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func followsOf(t testing.TB, client *bus.Client, renames ghrename.Renames) *Follows {
	t.Helper()
	return NewFollows(renames, mergenewstest.SessionLists(t, client), slog.Default())
}

func followersOf(t testing.TB, from *Follows, pulls ...mergestate.PullRequest) mergestate.Followers {
	t.Helper()
	found, err := from.Read(testwait.Context(t), pulls...)
	if err != nil {
		t.Fatalf("read who follows %v: %v", pulls, err)
	}
	return found
}
