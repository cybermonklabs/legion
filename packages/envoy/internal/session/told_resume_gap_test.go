package session

import (
	"bytes"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/store"
)

// An entry is JSON in the session bucket, so its told resume point (SessionEntry.ToldResumeGap)
// is written with its stream and sequence and read back whole (encodeSessionEntry, DecodeEntry),
// and an entry that records none writes no told_resume_gap key at all. A listener of a build
// that does not know the field reads the entry as it reads every other, and keeps the key among
// those it does not know (store.DecodeKeeping, store.EncodeKeeping), so its heartbeat hands the
// point on to this build's next registration.
func TestAToldResumePointSurvivesTheBucketAndIsOmittedWhenNil(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_told_encoded"
	told := SessionEntry{SessionID: sessionID, MachineID: "listener-a", UpdatedAt: time.Now().UnixMilli(), Projects: []string{},
		ToldResumeGap: &ToldResumePoint{StreamID: "stream-a", Seq: 41}}
	stored, err := encodeSessionEntry(told)
	if err != nil {
		t.Fatalf("encode the entry with a told resume point: %v", err)
	}
	read, err := DecodeEntry(sessionID, stored)
	if err != nil || !sameToldPoint(read.ToldResumeGap, told.ToldResumeGap) {
		t.Fatalf("DecodeEntry(%s) = %+v, %v; want the told resume point %+v", stored, read, err, told.ToldResumeGap)
	}

	none, err := encodeSessionEntry(SessionEntry{SessionID: sessionID, MachineID: "listener-a"})
	if err != nil {
		t.Fatalf("encode the entry with no told resume point: %v", err)
	}
	if bytes.Contains(none, []byte("told_resume_gap")) {
		t.Fatalf("an entry with no told resume point encodes as %s, want no told_resume_gap key", none)
	}

	// A build that does not know the field: its entry names every other key this one writes.
	type olderEntry struct {
		SessionID string   `json:"session_id"`
		MachineID string   `json:"machine_id"`
		Title     string   `json:"title"`
		UpdatedAt int64    `json:"updated_at"`
		Projects  []string `json:"projects"`
	}
	var older olderEntry
	unknown, err := store.DecodeKeeping(stored, &older, store.JSONKeys(reflect.TypeFor[olderEntry]()))
	if err != nil || older.MachineID != "listener-a" || older.SessionID != sessionID {
		t.Fatalf("an older build reads %s as %+v, %v; want its record", stored, older, err)
	}
	older.Title = "an older build's heartbeat"
	rewritten, err := store.EncodeKeeping(older, unknown)
	if err != nil {
		t.Fatalf("an older build writes the entry back: %v", err)
	}
	back, err := DecodeEntry(sessionID, rewritten)
	if err != nil || back.Title != older.Title || !sameToldPoint(back.ToldResumeGap, told.ToldResumeGap) {
		t.Fatalf("the older build's write %s reads as %+v, %v; want its title and the told resume point %+v", rewritten, back, err, told.ToldResumeGap)
	}
}

// A write of a session's entry that records no told resume point keeps the one the entry it
// replaces carries (PutWithin), so a heartbeat, which tells no gap from a point already told, keeps
// the record of it; a registration that records a point of its own replaces it. Control: with
// PutWithin's merge writing the entry's told point as given, the heartbeat drops the point and the
// row fails.
func TestAnEntryWriteKeepsTheToldResumePointOfTheEntryItReplaces(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	registry, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the registry: %v", err)
	}
	const sessionID = "ses_told_kept"
	stored := func(what string) SessionEntry {
		t.Helper()
		entry, err := registry.Refresh(t.Context(), sessionID)
		if err != nil {
			t.Fatalf("read %s's entry from the bucket after %s: %v", sessionID, what, err)
		}
		return entry
	}
	first := &ToldResumePoint{StreamID: "stream-a", Seq: 41}
	if err := registry.Put(sessionID, SessionEntry{MachineID: "listener-a", ToldResumeGap: first}); err != nil {
		t.Fatalf("the registration that told the gap: %v", err)
	}
	if err := registry.Put(sessionID, SessionEntry{MachineID: "listener-a", Title: "heartbeat"}); err != nil {
		t.Fatalf("the heartbeat: %v", err)
	}
	if got := stored("the heartbeat"); got.Title != "heartbeat" || !sameToldPoint(got.ToldResumeGap, first) {
		t.Fatalf("after a heartbeat that records no told resume point the entry is %+v, want the heartbeat's title and the told point %+v", got, first)
	}
	later := &ToldResumePoint{StreamID: "stream-a", Seq: 57}
	if err := registry.Put(sessionID, SessionEntry{MachineID: "listener-a", ToldResumeGap: later}); err != nil {
		t.Fatalf("the registration that told a later point's gap: %v", err)
	}
	if got := stored("the later registration"); !sameToldPoint(got.ToldResumeGap, later) {
		t.Fatalf("after a registration that told a later point's gap the entry is %+v, want the told point %+v", got, later)
	}
}

// A write that sets the told resume point writes its entry's point as it is where the entry it
// replaces still records the point its caller recorded, and an entry that records none then clears
// the stored one (PutSettingTold): a registration whose answer did not tell the point its earlier
// write recorded sets back the point that write replaced. Where another write since recorded
// another point, or none, the write keeps the stored one. Control: with the merge ignoring the
// recorded point, the two writes over another write's point, or none, set theirs and the row fails.
func TestAWriteThatSetsTheToldResumePointWritesItsEntrysPoint(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	registry, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the registry: %v", err)
	}
	const sessionID = "ses_told_set"
	earlier := &ToldResumePoint{StreamID: "stream-a", Seq: 41}
	recorded := &ToldResumePoint{StreamID: "stream-a", Seq: 57}
	another := &ToldResumePoint{StreamID: "stream-a", Seq: 63}
	record := func(what string, point *ToldResumePoint) {
		t.Helper()
		if err := registry.Put(sessionID, SessionEntry{MachineID: "listener-a", ToldResumeGap: point}); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	setBack := func(what string, entry SessionEntry, want *ToldResumePoint) {
		t.Helper()
		entry.MachineID, entry.Title = "listener-a", what
		if _, _, err := registry.PutSettingTold(t.Context(), sessionID, entry, recorded, nil); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		got, err := registry.Refresh(t.Context(), sessionID)
		if err != nil {
			t.Fatalf("read %s's entry from the bucket after %s: %v", sessionID, what, err)
		}
		if got.Title != what || !sameToldPoint(got.ToldResumeGap, want) {
			t.Errorf("after %s the entry holds title %q and the told point %+v, want its title and the told point %+v", what, got.Title, got.ToldResumeGap, want)
		}
	}
	record("the write that recorded a point", recorded)
	setBack("the write that sets back an earlier point", SessionEntry{ToldResumeGap: earlier}, earlier)
	record("the write that recorded the point again", recorded)
	setBack("the write that sets back none", SessionEntry{}, nil)
	setBack("the write after another write cleared the point", SessionEntry{ToldResumeGap: earlier}, nil)
	record("another write that recorded another point", another)
	setBack("the write after another write recorded another point", SessionEntry{ToldResumeGap: earlier}, another)
}
