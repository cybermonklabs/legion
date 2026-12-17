package mergebotstore_test

import (
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
)

const chainRepo = "acme/widgets"

// chainLink is a staging of members first and first+1, built on base, after the staging ahead
// (uuid.Nil for none).
func chainLink(t *testing.T, ahead uuid.UUID, base string, first int) mergebot.Staging {
	t.Helper()
	return mergebot.Staging{Repo: chainRepo, ID: newID(t), Group: newID(t), Ahead: ahead, BaseSHA: base,
		Members: []mergebot.Member{{Number: first, Head: fmt.Sprintf("head-%d", first)}, {Number: first + 1, Head: fmt.Sprintf("head-%d", first+1)}}}
}

// startBuilt starts link under depth and records its build at sha, failing the test unless both hold.
func startBuilt(t *testing.T, s *mergebotstore.Store, link mergebot.Staging, depth int, sha string) {
	t.Helper()
	if ok, err := s.StartStaging(t.Context(), link, depth); !ok || err != nil {
		t.Fatalf("start %s at depth %d = %v, %v", link.ID, depth, ok, err)
	}
	if ok, err := s.RecordStagingBuild(t.Context(), link.Repo, link.ID, sha, "tree-"+sha, []string{"c-" + sha, sha}); !ok || err != nil {
		t.Fatalf("build %s = %v, %v", link.ID, ok, err)
	}
}

func refused(t *testing.T, s *mergebotstore.Store, link mergebot.Staging, depth int, why string) {
	t.Helper()
	if ok, err := s.StartStaging(t.Context(), link, depth); ok || err != nil {
		t.Fatalf("%s: start at depth %d = %v, %v; want refused", why, depth, ok, err)
	}
}

// The chain depth bounds the repository's unended stagings: at depth 1 a second staging is refused
// whatever it names, and at depth 2 a follower built on the staging commit of the staging ahead
// starts beside it while a third is refused.
func TestMergeBotStagingStartsUpToTheRepositorysDepth(t *testing.T) {
	t.Parallel()
	t.Run("depth 1 refuses a second", func(t *testing.T) {
		t.Parallel()
		s, _ := openStore(t)
		first := chainLink(t, uuid.Nil, "main", 1)
		startBuilt(t, s, first, 1, "sha-1")
		refused(t, s, chainLink(t, first.ID, "sha-1", 3), 1, "a follower at depth 1")
		refused(t, s, chainLink(t, uuid.Nil, "main", 3), 1, "a second group on main at depth 1")
	})
	t.Run("depth 2 holds two and refuses a third", func(t *testing.T) {
		t.Parallel()
		s, _ := openStore(t)
		first := chainLink(t, uuid.Nil, "main", 1)
		startBuilt(t, s, first, 2, "sha-1")
		second := chainLink(t, first.ID, "sha-1", 3)
		startBuilt(t, s, second, 2, "sha-2")
		refused(t, s, chainLink(t, second.ID, "sha-2", 5), 2, "a third at depth 2")
		chain, _, err := s.InFlightStagings(t.Context(), chainRepo)
		if err != nil || len(chain) != 2 || chain[0].ID != first.ID || chain[1].ID != second.ID ||
			chain[0].Ahead != uuid.Nil || chain[1].Ahead != first.ID || chain[1].BaseSHA != "sha-1" {
			t.Fatalf("in flight = %+v, %v; want %s then its follower %s on sha-1", chain, err, first.ID, second.ID)
		}
		if head, _, found, err := s.InFlightStaging(t.Context(), chainRepo); err != nil || !found || head.ID != first.ID {
			t.Fatalf("head of the chain = %s, %t, %v; want %s", head.ID, found, err, first.ID)
		}
	})
	t.Run("a follower names the newest live staging and its staging commit", func(t *testing.T) {
		t.Parallel()
		s, _ := openStore(t)
		first := chainLink(t, uuid.Nil, "main", 1)
		if ok, err := s.StartStaging(t.Context(), first, 2); !ok || err != nil {
			t.Fatal(ok, err)
		}
		refused(t, s, chainLink(t, first.ID, "sha-1", 3), 2, "a follower of an unbuilt staging")
		if ok, err := s.RecordStagingBuild(t.Context(), chainRepo, first.ID, "sha-1", "tree-sha-1", []string{"sha-1"}); !ok || err != nil {
			t.Fatal(ok, err)
		}
		refused(t, s, chainLink(t, first.ID, "main", 3), 2, "a follower on main instead of its predecessor's commit")
		refused(t, s, chainLink(t, newID(t), "sha-1", 3), 2, "a follower of a staging that is not in flight")
		refused(t, s, chainLink(t, uuid.Nil, "main", 3), 2, "a second group on main while one is in flight")
		startBuilt(t, s, chainLink(t, first.ID, "sha-1", 3), 2, "sha-2") // control: the same follower, rightly named
	})
}
