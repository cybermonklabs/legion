package session

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/testwait"
)

// storedProjects is the projects key of sessionID's record as the bucket itself holds it, read
// past the store's copy, and whether the record carries the key at all.
func storedProjects(t *testing.T, known *KnownSessions, sessionID string) ([]string, bool) {
	t.Helper()
	entry, err := known.watch().KV().Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's record from the bucket: %v", sessionID, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(entry.Value(), &fields); err != nil {
		t.Fatalf("decode %s's record %s: %v", sessionID, entry.Value(), err)
	}
	raw, carried := fields["projects"]
	if !carried {
		return nil, false
	}
	var projects []string
	if err := json.Unmarshal(raw, &projects); err != nil {
		t.Fatalf("decode the projects of %s's record %s: %v", sessionID, entry.Value(), err)
	}
	return projects, true
}

// A known-session record keeps the projects its session last registered under
// (KnownSession.Projects), which the listener's stopped view reads, through every write that is no
// registration's - an interest change, a rewrite of unchanged content past the refresh age, a clean
// stop, a write carrying other projects, and one whose copy is behind the bucket's leader, which
// keeps the leader's - as it keeps the principal: only a registration writes them
// (RecordRegistrationWithin), from the registering token's list. A registration whose token lists
// none records none, and the bucket's record then carries no projects key, as the record of an
// earlier build, which no write that keeps them gives one.
//
// The negative control is writeWithin writing the projects the record handed to it carries: every
// subtest but the registration's own fails.
func TestKnownSessionsKeepTheProjectsTheRegistrationWrote(t *testing.T) {
	const (
		sessionID = "ses_projects"
		person    = "ada@example.com"
	)
	registered := []string{"PRIV", "PUB"}
	clock := &knownClock{at: time.Now()}
	known := openKnown(t, clock.Now)
	ctx := context.Background()
	requireProjects := func(t *testing.T, id, after string, want []string) {
		t.Helper()
		record, ok := known.Get(id)
		if !ok {
			t.Fatalf("after %s the store holds no record of %s", after, id)
		}
		if !slices.Equal(record.Projects, want) {
			t.Errorf("after %s the copy's record of %s lists projects %v, want %v", after, id, record.Projects, want)
		}
		stored, carried := storedProjects(t, known, id)
		if !slices.Equal(stored, want) || carried != (len(want) > 0) {
			t.Errorf("after %s the bucket's record of %s carries projects %v (key present %t), want %v", after, id, stored, carried, want)
		}
	}

	if err := register(t, known, KnownSession{SessionID: sessionID, Title: "registered", Topics: []string{"notifications.team.first"}, Principal: person, Projects: registered}); err != nil {
		t.Fatalf("record the registration: %v", err)
	}
	requireProjects(t, sessionID, "a registration under a token listing PRIV and PUB", registered)

	t.Run("an interest change, which carries none, keeps them", func(t *testing.T) {
		if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Title: "registered", Topics: []string{"notifications.team.second"}}); err != nil {
			t.Fatalf("record the interest change: %v", err)
		}
		requireProjects(t, sessionID, "an interest change", registered)
	})

	t.Run("a rewrite of unchanged content past the refresh age keeps them", func(t *testing.T) {
		before, _ := known.Get(sessionID)
		clock.set(clock.Now().Add(KnownSessionRefreshAge + time.Minute))
		if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Title: before.Title, Topics: before.Topics}); err != nil {
			t.Fatalf("rewrite the record: %v", err)
		}
		if record, _ := known.Get(sessionID); record.LastSeen != clock.Now().UnixMilli() {
			t.Fatalf("the rewrite left last_seen at %d, want the clock's %d: it was not written", record.LastSeen, clock.Now().UnixMilli())
		}
		requireProjects(t, sessionID, "a rewrite past the refresh age", registered)
	})

	t.Run("a clean stop keeps them", func(t *testing.T) {
		clock.set(clock.Now().Add(time.Minute))
		if err := known.TouchWithin(ctx, sessionID); err != nil {
			t.Fatalf("touch: %v", err)
		}
		if record, _ := known.Get(sessionID); record.LastSeen != clock.Now().UnixMilli() {
			t.Fatalf("the stop left last_seen at %d, want the clock's %d: it was not written", record.LastSeen, clock.Now().UnixMilli())
		}
		requireProjects(t, sessionID, "a clean stop", registered)
	})

	t.Run("a write that is no registration's keeps them, whatever projects the record carries, inside the refresh age and past it", func(t *testing.T) {
		before, _ := known.Get(sessionID)
		if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Title: before.Title, Topics: []string{"notifications.team.third"}, Projects: []string{"OTHER"}}); err != nil {
			t.Fatalf("record a write carrying other projects: %v", err)
		}
		requireProjects(t, sessionID, "a write carrying other projects", registered)
		clock.set(clock.Now().Add(KnownSessionRefreshAge + time.Minute))
		if err := known.RecordWithin(ctx, KnownSession{SessionID: sessionID, Title: before.Title, Topics: []string{"notifications.team.third"}, Projects: []string{"OTHER"}}); err != nil {
			t.Fatalf("record a write carrying other projects past the refresh age: %v", err)
		}
		requireProjects(t, sessionID, "a write carrying other projects past the refresh age", registered)
	})

	t.Run("a write whose copy is behind keeps the projects the bucket's leader holds", func(t *testing.T) {
		const behind = "ses_projects_behind"
		if err := register(t, known, KnownSession{SessionID: behind, Topics: []string{"notifications.team.behind"}, Principal: person, Projects: registered}); err != nil {
			t.Fatalf("record the first registration: %v", err)
		}
		// Another listener registers the session under a token listing OTHER; this listener's copy
		// has not applied it, and keeps the first registration's record behind a fence above that
		// write's revision.
		later := KnownSession{SessionID: behind, Topics: []string{"notifications.team.behind"}, LastSeen: clock.Now().UnixMilli(), Principal: person, PrincipalRecorded: true, Projects: []string{"OTHER"}}
		value, err := json.Marshal(later)
		if err != nil {
			t.Fatal(err)
		}
		watcher := known.watch()
		revision, err := watcher.KV().Put(behind, value)
		if err != nil {
			t.Fatalf("put %s's later registration: %v", behind, err)
		}
		_, epoch := watcher.Handle()
		stale := later
		stale.Projects = registered
		known.mu.Lock()
		known.records.Put(watcher, epoch, behind, newKnownRow(stale, kvchunk.Layout{}), revision+1000)
		known.mu.Unlock()
		if held, _ := known.Get(behind); !slices.Equal(held.Projects, registered) {
			t.Fatalf("the copy holds %v; the test needs it behind, at %v", held.Projects, registered)
		}
		if err := known.RecordWithin(ctx, KnownSession{SessionID: behind, Topics: []string{"notifications.team.behind-changed"}}); err != nil {
			t.Fatalf("record the interest change: %v", err)
		}
		if stored, _ := storedProjects(t, known, behind); !slices.Equal(stored, later.Projects) {
			t.Errorf("the bucket's record lists %v after the interest change; want the later registration's %v", stored, later.Projects)
		}
	})

	t.Run("a registration under a token listing none records none, and writes no projects key", func(t *testing.T) {
		before, _ := known.Get(sessionID)
		if err := register(t, known, KnownSession{SessionID: sessionID, Title: before.Title, Topics: before.Topics, Principal: person, Projects: []string{}}); err != nil {
			t.Fatalf("record the registration: %v", err)
		}
		requireProjects(t, sessionID, "a registration under a token listing none", nil)
	})

	t.Run("an earlier build's record lists none, and a write that keeps them writes none", func(t *testing.T) {
		const earlier = "ses_projects_earlier_build"
		value, err := json.Marshal(map[string]any{"session_id": earlier, "title": "an earlier build's", "topics": []string{"notifications.team.earlier"}, "last_seen": clock.Now().UnixMilli()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := known.watch().KV().Put(earlier, value); err != nil {
			t.Fatalf("put %s's record as an earlier build writes it: %v", earlier, err)
		}
		testwait.Eventually(t, "the watcher to deliver "+earlier+"'s record to the copy", func() bool {
			_, ok := known.Get(earlier)
			return ok
		})
		requireProjects(t, earlier, "an earlier build's write", nil)
		if err := known.RecordWithin(ctx, KnownSession{SessionID: earlier, Title: "an earlier build's", Topics: []string{"notifications.team.earlier-changed"}, Projects: registered}); err != nil {
			t.Fatalf("record the interest change: %v", err)
		}
		requireProjects(t, earlier, "an interest change carrying projects over an earlier build's record", nil)
	})
}
