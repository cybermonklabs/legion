package jsstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	discoveryInfo     = "$JS.API.STREAM.INFO." + marksTestStream
	discoveryGet      = "$JS.API.STREAM.MSG.GET." + marksTestStream
	discoveryHeld     = marksTestPrefix + "held.*"
	discoveryMarks    = marksTestPrefix + "mark.*"
	discoveryNotFound = `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`
)

type discoveryRequest struct {
	Subject string `json:"-"`
	Filter  string `json:"subjects_filter"`
	Offset  int    `json:"offset"`
	getRequest
}

func (f marksFixture) afterDiscoveryAnswer(t *testing.T, act func(req discoveryRequest, answer *nats.Msg) error) {
	t.Helper()
	request := f.reader.connection.requests
	f.reader.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		answer, err := request(ctx, msg)
		if err != nil || msg.Subject != discoveryInfo && msg.Subject != discoveryGet {
			return answer, err
		}
		req := discoveryRequest{Subject: msg.Subject}
		if len(msg.Data) != 0 {
			if err := json.Unmarshal(msg.Data, &req); err != nil {
				t.Fatal(err)
			}
		}
		if err := act(req, answer); err != nil {
			return nil, err
		}
		return answer, nil
	}
}

func splitDiscoveryPage(t *testing.T, answer *nats.Msg, size int) {
	t.Helper()
	changeRangeAnswer(t, answer, func(body map[string]any) {
		subjects, _ := body["state"].(map[string]any)["subjects"].(map[string]any)
		names := slices.Sorted(maps.Keys(subjects))
		for _, name := range names[min(size, len(names)):] {
			delete(subjects, name)
		}
		body["limit"] = size
	})
}

func (f marksFixture) putMarksKeys(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		f.put(t, native.MarksBucket, key, []byte("{}"), nil)
	}
}

func marksEntries(keys ...string) []*jetstream.RawStreamMsg {
	var entries []*jetstream.RawStreamMsg
	for _, key := range keys {
		entries = append(entries, &jetstream.RawStreamMsg{Subject: marksTestPrefix + key, Data: []byte("{}")})
	}
	return entries
}

func wantDiscovery(t *testing.T, got MarkDiscovery, err error, streamID string, through uint64, sessions map[string]uint64) {
	t.Helper()
	want := MarkDiscovery{Through: native.MarkPosition{StreamID: streamID, Seq: through}}
	for _, session := range slices.Sorted(maps.Keys(sessions)) {
		want.Sessions = append(want.Sessions, MarkObservation{
			Session: session, Observed: native.MarkPosition{StreamID: streamID, Seq: sessions[session]},
		})
	}
	if err != nil || got.Through != want.Through || !slices.Equal(got.Sessions, want.Sessions) {
		t.Fatalf("discovery = %+v, %v; want %+v", got, err, want)
	}
}

func wantNoDiscovery(t *testing.T, got MarkDiscovery, err error) {
	t.Helper()
	if !errors.Is(err, ErrMarksUnavailable) || got.Through != (native.MarkPosition{}) || got.Sessions != nil {
		t.Fatalf("a failed discovery answered %+v, %v", got, err)
	}
}

func TestMarksDiscoveryStartupUnitesHeldAndMarkedSessions(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	f.put(t, native.MarksBucket, "held.ses_held", nil, nil)
	f.mark(t, true)
	f.put(t, native.MarksBucket, marksTestHeld, nil, nil)
	f.putMarksKeys(t, "mark.ses_undecodable")
	f.put(t, native.MarksBucket, "mark.ses_deleted", nil, nats.Header{"KV-Operation": {"DEL"}})
	f.putMarksKeys(t, "markheld.ses_other", "fanout-fence")
	got, err := f.reader.Discover(t.Context(), native.MarkPosition{})
	wantDiscovery(t, got, err, marksTestID, 8, map[string]uint64{
		"ses_deleted": 8, "ses_held": 8, "ses_marked": 8, "ses_undecodable": 8,
	})
}

func TestMarksDiscoveryKeepsASessionThatSettlesBetweenTheListings(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	f.putMarksKeys(t, "held.ses_settled", "held.ses_waiting")
	listing, settled := false, false
	f.afterDiscoveryAnswer(t, func(req discoveryRequest, _ *nats.Msg) error {
		switch {
		case req.Subject != discoveryInfo:
		case req.Filter == discoveryMarks && !settled:
			t.Error("the marks were listed before the listing of held sessions closed")
			listing = true
		case req.Filter != "":
			listing = true
		case listing && !settled:
			settled = true
			f.putMarksKeys(t, "mark.ses_settled")
			f.remove(t, native.MarksBucket, 2)
		}
		return nil
	})
	got, err := f.reader.Discover(t.Context(), native.MarkPosition{})
	if !settled {
		t.Fatal("the session never settled between two listings")
	}
	wantDiscovery(t, got, err, marksTestID, 3, map[string]uint64{"ses_settled": 4, "ses_waiting": 3})
}

func TestMarksDiscoveryRefusesAMarkListingFromBeforeTheHeldListing(t *testing.T) {
	for _, recovers := range []bool{true, false} {
		t.Run("recovers="+strconv.FormatBool(recovers), func(t *testing.T) {
			t.Parallel()
			f := newMarksFixture(t)
			f.putMarksKeys(t, "held.ses_held", "mark.ses_marked")
			attempts, marks := 0, false
			f.afterDiscoveryAnswer(t, func(req discoveryRequest, answer *nats.Msg) error {
				if req.Filter == discoveryHeld {
					attempts++
				}
				if req.Filter != "" {
					marks = req.Filter == discoveryMarks
				}
				if marks && !(recovers && attempts == 2) {
					changeRangeAnswer(t, answer, func(body map[string]any) { body["state"].(map[string]any)["last_seq"] = 2 })
				}
				return nil
			})
			got, err := f.reader.Discover(t.Context(), native.MarkPosition{})
			if recovers {
				wantDiscovery(t, got, err, marksTestID, 3, map[string]uint64{"ses_held": 3, "ses_marked": 3})
				return
			}
			wantNoDiscovery(t, got, err)
			if attempts != 3 {
				t.Fatalf("the older mark listing was taken %d times", attempts)
			}
		})
	}
}

func TestMarksDiscoveryReadsEveryPageOfBothListings(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	f.putMarksKeys(t,
		"held.ses_1", "held.ses_2", "held.ses_3", "held.ses_4", "held.ses_5",
		"mark.ses_4", "mark.ses_5", "mark.ses_6", "mark.ses_7", "mark.ses_8",
	)
	f.afterDiscoveryAnswer(t, func(req discoveryRequest, answer *nats.Msg) error {
		if req.Subject == discoveryGet {
			t.Error("the startup listing read a key")
		}
		if req.Filter != "" {
			splitDiscoveryPage(t, answer, 2)
		}
		return nil
	})
	got, err := f.reader.Discover(t.Context(), native.MarkPosition{})
	wantDiscovery(t, got, err, marksTestID, 11, map[string]uint64{
		"ses_1": 11, "ses_2": 11, "ses_3": 11, "ses_4": 11, "ses_5": 11, "ses_6": 11, "ses_7": 11, "ses_8": 11,
	})
}

func TestMarksDiscoveryListsAgainWhenTheBucketMovesDuringAListing(t *testing.T) {
	remove := func(t *testing.T, f marksFixture) { f.remove(t, native.MarksBucket, 2) }
	insert := func(t *testing.T, f marksFixture) { f.putMarksKeys(t, "mark.ses_aa") }
	fence := func(t *testing.T, f marksFixture) { f.putMarksKeys(t, "fanout-fence") }
	for name, row := range map[string]struct {
		offset  int
		move    func(*testing.T, marksFixture)
		through uint64
		want    map[string]uint64
	}{
		"a mark is deleted between the pages": {
			offset: 0, move: remove, through: 5, want: map[string]uint64{"ses_b": 5, "ses_c": 5, "ses_d": 5},
		},
		"a mark is deleted before the closing read": {
			offset: 2, move: remove, through: 5, want: map[string]uint64{"ses_b": 5, "ses_c": 5, "ses_d": 5},
		},
		"a mark is written between the pages": {
			offset: 0, move: insert, through: 6, want: map[string]uint64{"ses_a": 6, "ses_aa": 6, "ses_b": 6, "ses_c": 6, "ses_d": 6},
		},
		"a mark is written before the closing read": {
			offset: 2, move: insert, through: 6, want: map[string]uint64{"ses_a": 6, "ses_aa": 6, "ses_b": 6, "ses_c": 6, "ses_d": 6},
		},
		"another key is written between the pages": {
			offset: 0, move: fence, through: 6, want: map[string]uint64{"ses_a": 6, "ses_b": 6, "ses_c": 6, "ses_d": 6},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newMarksFixture(t)
			f.putMarksKeys(t, "mark.ses_a", "mark.ses_b", "mark.ses_c", "mark.ses_d")
			attempts, moved := 0, false
			f.afterDiscoveryAnswer(t, func(req discoveryRequest, answer *nats.Msg) error {
				if req.Filter == discoveryHeld {
					attempts++
				}
				if req.Filter == discoveryMarks {
					splitDiscoveryPage(t, answer, 2)
					if req.Offset == row.offset && !moved {
						moved = true
						row.move(t, f)
					}
				}
				return nil
			})
			got, err := f.reader.Discover(t.Context(), native.MarkPosition{})
			wantDiscovery(t, got, err, marksTestID, row.through, row.want)
			if attempts != 2 {
				t.Fatalf("the moved bucket was read whole %d times, want 2", attempts)
			}
		})
	}
}

func TestMarksDiscoveryIsUnavailableWhenEveryListingMoves(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	f.putMarksKeys(t, "mark.ses_a")
	attempts := 0
	f.afterDiscoveryAnswer(t, func(req discoveryRequest, _ *nats.Msg) error {
		if req.Filter == discoveryHeld {
			attempts++
			f.putMarksKeys(t, "fanout-fence")
		}
		return nil
	})
	got, err := f.reader.Discover(t.Context(), native.MarkPosition{})
	wantNoDiscovery(t, got, err)
	if attempts != 3 {
		t.Fatalf("the moving bucket was read %d times", attempts)
	}
}

func TestMarksDiscoveryStartsAgainWhenTheHistoryIsReplacedBetweenTheListings(t *testing.T) {
	for name, identity := range map[string]string{"another identity": "marks-replaced", "the same identity": marksTestID} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newMarksFixture(t)
			f.putMarksKeys(t, "held.ses_held", "mark.ses_marked")
			held, replaced := false, false
			f.afterDiscoveryAnswer(t, func(req discoveryRequest, _ *nats.Msg) error {
				held = held || req.Filter == discoveryHeld
				if held && !replaced && req.Subject == discoveryInfo && req.Filter == "" {
					replaced = true
					f.recreate(t, native.MarksBucket, identity, marksEntries("held.ses_new", "mark.ses_marked", "fanout-fence", "roles-fence")...)
				}
				return nil
			})
			got, err := f.reader.Discover(t.Context(), native.MarkPosition{})
			if !replaced {
				t.Fatal("the history was never replaced between two listings")
			}
			wantDiscovery(t, got, err, identity, 4, map[string]uint64{"ses_marked": 4, "ses_new": 4})
		})
	}
}

func TestMarksDiscoveryRefusesUnusableListings(t *testing.T) {
	lastPage := func(change func(body, state map[string]any)) func(discoveryRequest, map[string]any) {
		return func(req discoveryRequest, body map[string]any) {
			if req.Filter == discoveryMarks && req.Offset == 1 {
				change(body, body["state"].(map[string]any))
			}
		}
	}
	lastSubjects := func(subjects map[string]any) func(discoveryRequest, map[string]any) {
		return lastPage(func(_, state map[string]any) { state["subjects"] = subjects })
	}
	metadata := func(body map[string]any) map[string]any {
		return body["config"].(map[string]any)["metadata"].(map[string]any)
	}
	for name, change := range map[string]func(discoveryRequest, map[string]any){
		"a page stops short":              lastSubjects(nil),
		"a page holds more than its rest": lastSubjects(map[string]any{discoveryMarkSubject("ses_b"): 1, discoveryMarkSubject("ses_c"): 1}),
		"a page repeats a subject":        lastSubjects(map[string]any{discoveryMarkSubject("ses_a"): 1}),
		"a page names another key":        lastSubjects(map[string]any{discoveryMarkSubject("ses.b"): 1}),
		"a page counts no message":        lastSubjects(map[string]any{discoveryMarkSubject("ses_b"): 0}),
		"a page names another offset":     lastPage(func(body, _ map[string]any) { body["offset"] = 0 }),
		"a page names another total":      lastPage(func(body, _ map[string]any) { body["total"] = 3 }),
		"a page names another count":      lastPage(func(_, state map[string]any) { state["messages"] = 99 }),
		"a page names another creation":   lastPage(func(body, _ map[string]any) { body["created"] = "2020-01-01T00:00:00Z" }),
		"a page names another identity":   lastPage(func(body, _ map[string]any) { metadata(body)[bus.StreamIDMetadataKey] = "marks-other" }),
		"an answer omits the count": func(_ discoveryRequest, body map[string]any) {
			delete(body["state"].(map[string]any), "messages")
		},
		"an answer omits the identity": func(_ discoveryRequest, body map[string]any) { delete(metadata(body), bus.StreamIDMetadataKey) },
		"an answer omits the creation": func(_ discoveryRequest, body map[string]any) { delete(body, "created") },
		"an answer names no leader":    func(_ discoveryRequest, body map[string]any) { body["cluster"] = map[string]any{} },
		"an answer names another stream": func(_ discoveryRequest, body map[string]any) {
			body["config"].(map[string]any)["name"] = "KV_other"
		},
		"an answer is an error": func(_ discoveryRequest, body map[string]any) {
			body["error"] = map[string]any{"code": 503, "err_code": 10008, "description": "JetStream system temporarily unavailable"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newMarksFixture(t)
			f.putMarksKeys(t, "mark.ses_a", "mark.ses_b")
			f.afterDiscoveryAnswer(t, func(req discoveryRequest, answer *nats.Msg) error {
				if req.Subject != discoveryInfo {
					return nil
				}
				if req.Filter == discoveryMarks {
					splitDiscoveryPage(t, answer, 1)
				}
				changeRangeAnswer(t, answer, func(body map[string]any) { change(req, body) })
				return nil
			})
			got, err := f.reader.Discover(t.Context(), native.MarkPosition{})
			wantNoDiscovery(t, got, err)
		})
	}
}

func discoveryMarkSubject(session string) string { return marksTestPrefix + "mark." + session }

func TestMarksDiscoveryFindsEveryRewriteAboveTheCheckpoint(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	f.mark(t, false)
	f.putMarksKeys(t, "mark.ses_quiet")
	first, err := f.reader.Discover(t.Context(), native.MarkPosition{})
	wantDiscovery(t, first, err, marksTestID, 3, map[string]uint64{"ses_marked": 3, "ses_quiet": 3})
	f.mark(t, true)
	f.mark(t, false)
	f.putMarksKeys(t, "fanout-fence")
	f.put(t, native.MarksBucket, "mark.ses_second", nil, nats.Header{"KV-Operation": {"UNKNOWN"}})
	f.put(t, native.MarksBucket, "mark.ses_quiet", nil, nats.Header{"KV-Operation": {"DEL"}})
	f.putMarksKeys(t, "markheld.ses_other")
	got, err := f.reader.Discover(t.Context(), first.Through)
	wantDiscovery(t, got, err, marksTestID, 9, map[string]uint64{"ses_marked": 5, "ses_quiet": 8, "ses_second": 7})
}

func TestMarksDiscoveryKeepsTheHighestRetainedSequenceOfEachSession(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	f.configure(t, native.MarksBucket, func(config *jetstream.StreamConfig) { config.MaxMsgsPerSubject = 4 })
	f.putMarksKeys(t, "mark.ses_a", "mark.ses_b", "mark.ses_a", "mark.ses_c", "mark.ses_a")
	got, err := f.reader.Discover(t.Context(), native.MarkPosition{StreamID: marksTestID, Seq: 1})
	wantDiscovery(t, got, err, marksTestID, 6, map[string]uint64{"ses_a": 6, "ses_b": 3, "ses_c": 5})
}

func TestMarksDiscoveryWalksOnlyFromTheCheckpointThroughTheCapturedTail(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	f.putMarksKeys(t, "mark.ses_a", "mark.ses_b", "mark.ses_c")
	got, err := f.reader.Discover(t.Context(), native.MarkPosition{StreamID: marksTestID, Seq: 4})
	wantDiscovery(t, got, err, marksTestID, 4, nil)
	future := 0
	f.afterDiscoveryAnswer(t, func(req discoveryRequest, _ *nats.Msg) error {
		if req.Next != "" {
			future++
			f.putMarksKeys(t, fmt.Sprintf("mark.ses_future_%d", future))
		}
		return nil
	})
	got, err = f.reader.Discover(t.Context(), native.MarkPosition{StreamID: marksTestID, Seq: 2})
	wantDiscovery(t, got, err, marksTestID, 4, map[string]uint64{"ses_b": 3, "ses_c": 4})
	got, err = f.reader.Discover(t.Context(), got.Through)
	wantDiscovery(t, got, err, marksTestID, 6, map[string]uint64{"ses_future_1": 5, "ses_future_2": 6})
}

func TestMarksDiscoveryWalksAgainWhenAMarkIsDeletedDuringTheWalk(t *testing.T) {
	for name, row := range map[string]struct {
		at, remove uint64
		want       map[string]uint64
	}{
		"a mark it has read":     {at: 4, remove: 3, want: map[string]uint64{"ses_c": 4}},
		"a mark it has not read": {at: 3, remove: 4, want: map[string]uint64{"ses_b": 3}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newMarksFixture(t)
			f.putMarksKeys(t, "mark.ses_a", "mark.ses_b", "mark.ses_c")
			removed := false
			f.afterDiscoveryAnswer(t, func(req discoveryRequest, _ *nats.Msg) error {
				if req.Next != "" && req.Sequence == row.at && !removed {
					removed = true
					f.remove(t, native.MarksBucket, row.remove)
				}
				return nil
			})
			got, err := f.reader.Discover(t.Context(), native.MarkPosition{StreamID: marksTestID, Seq: 2})
			if !removed {
				t.Fatal("the mark was never deleted during the walk")
			}
			wantDiscovery(t, got, err, marksTestID, 4, row.want)
		})
	}
}

func TestMarksDiscoveryListsTheWholeBucketWithoutAUsableCheckpoint(t *testing.T) {
	for name, after := range map[string]native.MarkPosition{
		"no checkpoint":                    {},
		"a checkpoint of another identity": {StreamID: "marks-before", Seq: 4},
		"a checkpoint above the tail":      {StreamID: marksTestID, Seq: 900},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newMarksFixture(t)
			f.putMarksKeys(t, "held.ses_held", "mark.ses_marked", "fanout-fence")
			got, err := f.reader.Discover(t.Context(), after)
			wantDiscovery(t, got, err, marksTestID, 4, map[string]uint64{"ses_held": 4, "ses_marked": 4})
		})
	}
}

func TestMarksDiscoveryListsTheWholeBucketWhenItsHistoryIsReplacedDuringTheWalk(t *testing.T) {
	for name, identity := range map[string]string{"another identity": "marks-replaced", "the same identity": marksTestID} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newMarksFixture(t)
			f.putMarksKeys(t, "held.ses_held", "mark.ses_a", "mark.ses_b")
			replaced := false
			f.afterDiscoveryAnswer(t, func(req discoveryRequest, _ *nats.Msg) error {
				if req.Next != "" && !replaced {
					replaced = true
					f.recreate(t, native.MarksBucket, identity, marksEntries("held.ses_held", "mark.ses_a", "mark.ses_b", "mark.ses_c", "fanout-fence")...)
				}
				return nil
			})
			got, err := f.reader.Discover(t.Context(), native.MarkPosition{StreamID: marksTestID, Seq: 3})
			if !replaced {
				t.Fatal("the history was never replaced during the walk")
			}
			wantDiscovery(t, got, err, identity, 5, map[string]uint64{"ses_a": 5, "ses_b": 5, "ses_c": 5, "ses_held": 5})
		})
	}
}

func TestMarksDiscoveryListsTheWholeBucketWhenItsHistoryIsReplacedBetweenDiscoveries(t *testing.T) {
	for name, row := range map[string]struct {
		after   native.MarkPosition
		first   map[string]uint64
		entries []string
		tail    uint64
		want    map[string]uint64
	}{
		"an equal tail after a listing": {
			first:   map[string]uint64{"ses_old": 3},
			entries: []string{"held.ses_new", "mark.ses_early", "fanout-fence"},
			tail:    3,
			want:    map[string]uint64{"ses_early": 3, "ses_new": 3},
		},
		"a higher tail after a listing": {
			first:   map[string]uint64{"ses_old": 3},
			entries: []string{"held.ses_new", "mark.ses_early", "fanout-fence", "mark.ses_late"},
			tail:    4,
			want:    map[string]uint64{"ses_early": 4, "ses_late": 4, "ses_new": 4},
		},
		"a higher tail after a walk": {
			after:   native.MarkPosition{StreamID: marksTestID, Seq: 1},
			first:   map[string]uint64{"ses_old": 2},
			entries: []string{"held.ses_new", "mark.ses_early", "fanout-fence", "mark.ses_late"},
			tail:    4,
			want:    map[string]uint64{"ses_early": 4, "ses_late": 4, "ses_new": 4},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newMarksFixture(t)
			f.putMarksKeys(t, "mark.ses_old", "fanout-fence")
			first, err := f.reader.Discover(t.Context(), row.after)
			wantDiscovery(t, first, err, marksTestID, 3, row.first)
			f.recreate(t, native.MarksBucket, marksTestID, marksEntries(row.entries...)...)
			got, err := f.reader.Discover(t.Context(), first.Through)
			wantDiscovery(t, got, err, marksTestID, row.tail, row.want)
		})
	}
}

func TestMarksDiscoveryWalksFromTheCheckpointOfAReplacementHistory(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	f.putMarksKeys(t, "mark.ses_old", "fanout-fence")
	first, err := f.reader.Discover(t.Context(), native.MarkPosition{})
	wantDiscovery(t, first, err, marksTestID, 3, map[string]uint64{"ses_old": 3})
	f.recreate(t, native.MarksBucket, marksTestID, marksEntries("held.ses_new", "mark.ses_early", "fanout-fence", "mark.ses_late")...)
	whole, err := f.reader.Discover(t.Context(), first.Through)
	wantDiscovery(t, whole, err, marksTestID, 4, map[string]uint64{"ses_early": 4, "ses_late": 4, "ses_new": 4})
	f.putMarksKeys(t, "mark.ses_next")
	got, err := f.reader.Discover(t.Context(), whole.Through)
	wantDiscovery(t, got, err, marksTestID, 5, map[string]uint64{"ses_next": 5})
}

func TestMarksDiscoveryListsTheWholeBucketUntilTheCallerLeavesAStaleCheckpoint(t *testing.T) {
	replacement := marksEntries("held.ses_new", "mark.ses_early", "fanout-fence", "mark.ses_late")
	whole := map[string]uint64{"ses_early": 4, "ses_late": 4, "ses_new": 4}
	for name, before := range map[string]func(*testing.T, marksFixture, native.MarkPosition){
		"the first scan failed": func(t *testing.T, f marksFixture, after native.MarkPosition) {
			f.recreate(t, native.MarksBucket, marksTestID, replacement...)
			healthy := f.reader.connection.requests
			f.afterDiscoveryAnswer(t, func(req discoveryRequest, _ *nats.Msg) error {
				if req.Filter == discoveryMarks || req.Subject == discoveryGet {
					return nats.ErrTimeout
				}
				return nil
			})
			got, err := f.reader.Discover(t.Context(), after)
			wantNoDiscovery(t, got, err)
			f.reader.connection.requests = healthy
		},
		"the first scan was not scheduled": func(t *testing.T, f marksFixture, after native.MarkPosition) {
			f.recreate(t, native.MarksBucket, marksTestID, replacement...)
			got, err := f.reader.Discover(t.Context(), after)
			wantDiscovery(t, got, err, marksTestID, 4, whole)
		},
		"the tail rolled back and grew": func(t *testing.T, f marksFixture, after native.MarkPosition) {
			f.recreate(t, native.MarksBucket, marksTestID, marksEntries("held.ses_new")...)
			got, err := f.reader.Discover(t.Context(), after)
			wantDiscovery(t, got, err, marksTestID, 1, map[string]uint64{"ses_new": 1})
			f.putMarksKeys(t, "mark.ses_early", "fanout-fence", "mark.ses_late")
		},
		"the history was replaced during a walk": func(t *testing.T, f marksFixture, after native.MarkPosition) {
			f.putMarksKeys(t, "mark.ses_walked")
			healthy, replaced := f.reader.connection.requests, false
			f.afterDiscoveryAnswer(t, func(req discoveryRequest, _ *nats.Msg) error {
				if req.Next != "" && !replaced {
					replaced = true
					f.recreate(t, native.MarksBucket, marksTestID, replacement...)
				}
				return nil
			})
			got, err := f.reader.Discover(t.Context(), after)
			wantDiscovery(t, got, err, marksTestID, 4, whole)
			f.reader.connection.requests = healthy
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newMarksFixture(t)
			f.putMarksKeys(t, "mark.ses_old", "fanout-fence")
			first, err := f.reader.Discover(t.Context(), native.MarkPosition{})
			wantDiscovery(t, first, err, marksTestID, 3, map[string]uint64{"ses_old": 3})
			before(t, f, first.Through)
			got, err := f.reader.Discover(t.Context(), first.Through)
			wantDiscovery(t, got, err, marksTestID, 4, whole)
		})
	}
}

func TestMarksDiscoveryListsTheWholeBucketWhenTheTailFallsBelowTheLastDiscovery(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	f.putMarksKeys(t, "mark.ses_a", "mark.ses_b", "fanout-fence")
	after := native.MarkPosition{StreamID: marksTestID, Seq: 2}
	got, err := f.reader.Discover(t.Context(), after)
	wantDiscovery(t, got, err, marksTestID, 4, map[string]uint64{"ses_b": 3})
	f.afterDiscoveryAnswer(t, func(req discoveryRequest, answer *nats.Msg) error {
		if req.Subject == discoveryInfo {
			changeRangeAnswer(t, answer, func(body map[string]any) { body["state"].(map[string]any)["last_seq"] = 3 })
		}
		return nil
	})
	got, err = f.reader.Discover(t.Context(), after)
	wantDiscovery(t, got, err, marksTestID, 3, map[string]uint64{"ses_a": 3, "ses_b": 3})
}

func TestMarksDiscoveryRemembersAStaleCheckpointWhenItsFirstScanFails(t *testing.T) {
	replacement := marksEntries("held.ses_new", "mark.ses_early", "fanout-fence", "mark.ses_late")
	held := replacement[:1]
	for name, row := range map[string]struct {
		before     func(*testing.T, marksFixture)
		duringWalk func(*testing.T, marksFixture)
		after      func(*testing.T, marksFixture)
	}{
		"the history was replaced during the walk": {
			before:     func(t *testing.T, f marksFixture) { f.putMarksKeys(t, "mark.ses_walked") },
			duringWalk: func(t *testing.T, f marksFixture) { f.recreate(t, native.MarksBucket, marksTestID, replacement...) },
			after:      func(*testing.T, marksFixture) {},
		},
		"the tail was below the checkpoint and grew": {
			before:     func(t *testing.T, f marksFixture) { f.recreate(t, native.MarksBucket, marksTestID, held...) },
			duringWalk: func(t *testing.T, _ marksFixture) { t.Error("a checkpoint above the tail was walked from") },
			after: func(t *testing.T, f marksFixture) {
				f.putMarksKeys(t, "mark.ses_early", "fanout-fence", "mark.ses_late")
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newMarksFixture(t)
			f.putMarksKeys(t, "mark.ses_old", "fanout-fence")
			row.before(t, f)
			healthy, walked := f.reader.connection.requests, false
			f.afterDiscoveryAnswer(t, func(req discoveryRequest, _ *nats.Msg) error {
				if req.Filter == discoveryMarks {
					return nats.ErrTimeout
				}
				if req.Next != "" && !walked {
					walked = true
					row.duringWalk(t, f)
				}
				return nil
			})
			after := native.MarkPosition{StreamID: marksTestID, Seq: 3}
			got, err := f.reader.Discover(t.Context(), after)
			wantNoDiscovery(t, got, err)
			f.reader.connection.requests = healthy
			row.after(t, f)
			got, err = f.reader.Discover(t.Context(), after)
			wantDiscovery(t, got, err, marksTestID, 4, map[string]uint64{"ses_early": 4, "ses_late": 4, "ses_new": 4})
		})
	}
}

func TestMarksDiscoveryKeepsNoResultOfAnIncompleteWalk(t *testing.T) {
	unanswered := errors.New("the leader does not answer")
	message := func(applies func(discoveryRequest) bool, change func(message map[string]any)) func(*testing.T, discoveryRequest, *nats.Msg) error {
		return func(t *testing.T, req discoveryRequest, answer *nats.Msg) error {
			if applies(req) {
				changeRangeAnswer(t, answer, func(body map[string]any) { change(body["message"].(map[string]any)) })
			}
			return nil
		}
	}
	data := func(applies func(discoveryRequest) bool, raw string) func(*testing.T, discoveryRequest, *nats.Msg) error {
		return func(_ *testing.T, req discoveryRequest, answer *nats.Msg) error {
			if applies(req) {
				answer.Data = []byte(raw)
			}
			return nil
		}
	}
	next := func(req discoveryRequest) bool { return req.Next != "" }
	second := func(req discoveryRequest) bool { return req.Next != "" && req.Sequence == 3 }
	last := func(req discoveryRequest) bool { return req.Last != "" }
	for name, fault := range map[string]func(*testing.T, discoveryRequest, *nats.Msg) error{
		"every get misses":          data(func(req discoveryRequest) bool { return req.Subject == discoveryGet }, discoveryNotFound),
		"the first mark is missed":  data(next, discoveryNotFound),
		"a later mark is missed":    data(second, discoveryNotFound),
		"a get answers an error":    data(second, `{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`),
		"a get does not decode":     data(second, `{`),
		"a get holds no message":    data(second, `{}`),
		"a mark names another key":  message(second, func(message map[string]any) { message["subject"] = marksTestPrefix + "fanout-fence" }),
		"a mark names no session":   message(second, func(message map[string]any) { message["subject"] = discoveryMarkSubject("ses.b") }),
		"a mark repeats a sequence": message(second, func(message map[string]any) { message["seq"] = 2 }),
		"a mark is past the tail":   message(second, func(message map[string]any) { message["seq"] = 900 }),
		"a mark has no sequence":    message(second, func(message map[string]any) { delete(message, "seq") }),
		"a mark has no stored time": message(second, func(message map[string]any) { delete(message, "time") }),
		"the last mark is misnamed": message(last, func(message map[string]any) { message["subject"] = marksTestPrefix + "fanout-fence" }),
		"a get is never answered": func(_ *testing.T, req discoveryRequest, _ *nats.Msg) error {
			if second(req) {
				return unanswered
			}
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newMarksFixture(t)
			f.putMarksKeys(t, "mark.ses_a", "mark.ses_b")
			healthy := f.reader.connection.requests
			f.afterDiscoveryAnswer(t, func(req discoveryRequest, answer *nats.Msg) error { return fault(t, req, answer) })
			after := native.MarkPosition{StreamID: marksTestID, Seq: 1}
			got, err := f.reader.Discover(t.Context(), after)
			wantNoDiscovery(t, got, err)
			f.reader.connection.requests = healthy
			got, err = f.reader.Discover(t.Context(), after)
			wantDiscovery(t, got, err, marksTestID, 3, map[string]uint64{"ses_a": 2, "ses_b": 3})
		})
	}
}

func TestMarksDiscoveryWalksAgainAfterOneMissedMark(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	f.putMarksKeys(t, "mark.ses_a", "mark.ses_b")
	missed := false
	f.afterDiscoveryAnswer(t, func(req discoveryRequest, answer *nats.Msg) error {
		if req.Next != "" && req.Sequence == 3 && !missed {
			missed = true
			answer.Data = []byte(discoveryNotFound)
		}
		return nil
	})
	got, err := f.reader.Discover(t.Context(), native.MarkPosition{StreamID: marksTestID, Seq: 1})
	if !missed {
		t.Fatal("the walk never asked for the second mark")
	}
	wantDiscovery(t, got, err, marksTestID, 3, map[string]uint64{"ses_a": 2, "ses_b": 3})
}

func TestMarksDiscoveryAdvancesPastKeysThatMarkNoSession(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	first, err := f.reader.Discover(t.Context(), native.MarkPosition{})
	wantDiscovery(t, first, err, marksTestID, 1, nil)
	f.putMarksKeys(t, "fanout-fence")
	got, err := f.reader.Discover(t.Context(), first.Through)
	wantDiscovery(t, got, err, marksTestID, 2, nil)
}

func TestMarksDiscoveryOfAnEmptyStreamGivesNoCheckpoint(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	f.recreate(t, native.MarksBucket, marksTestID)
	empty, err := f.reader.Discover(t.Context(), native.MarkPosition{})
	if err != nil || empty.Through != (native.MarkPosition{}) || len(empty.Sessions) != 0 {
		t.Fatalf("the discovery of an empty stream = %+v, %v", empty, err)
	}
	f.putMarksKeys(t, "held.ses_held")
	got, err := f.reader.Discover(t.Context(), empty.Through)
	wantDiscovery(t, got, err, marksTestID, 1, map[string]uint64{"ses_held": 1})
}

func TestMarksDiscoveryRefusesAnIncompleteCheckpointBeforeStorage(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	requests := 0
	request := f.reader.connection.requests
	f.reader.connection.requests = func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		requests++
		return request(ctx, msg)
	}
	for _, after := range []native.MarkPosition{{Seq: 1}, {StreamID: marksTestID}} {
		got, err := f.reader.Discover(t.Context(), after)
		if err == nil || errors.Is(err, ErrMarksUnavailable) || got.Through != (native.MarkPosition{}) || got.Sessions != nil || requests != 0 {
			t.Fatalf("the discovery after %+v = %+v, %v, %d requests", after, got, err, requests)
		}
	}
}

func TestMarksDiscoveryEndsWithItsCallerAttemptAndConnection(t *testing.T) {
	for mode, after := range map[string]native.MarkPosition{"startup": {}, "walk": {StreamID: marksTestID, Seq: 1}} {
		for _, source := range []string{"caller", "attempt", "connection"} {
			t.Run(mode+"/"+source, func(t *testing.T) {
				t.Parallel()
				f := newMarksFixture(t)
				f.putMarksKeys(t, "mark.ses_a")
				answers, stopAt := 0, -1
				var stop func()
				f.afterDiscoveryAnswer(t, func(discoveryRequest, *nats.Msg) error {
					if answers++; answers == stopAt {
						stop()
					}
					return nil
				})
				if _, err := f.reader.Discover(t.Context(), after); err != nil {
					t.Fatal(err)
				}
				whole := answers
				stopAt = 0
				if source == "connection" {
					stopAt = whole
				}
				for ; stopAt <= whole; stopAt++ {
					answers = 0
					ctx, cancel := context.WithCancel(t.Context())
					attempt, end := context.WithCancel(t.Context())
					f.reader.connection.attempt = attempt
					want := context.Canceled
					switch source {
					case "caller":
						stop = cancel
					case "attempt":
						stop = end
					case "connection":
						stop, want = f.conn.Close, nats.ErrConnectionClosed
					}
					if stopAt == 0 {
						stop()
					}
					got, err := f.reader.Discover(ctx, after)
					cancel()
					end()
					wantNoDiscovery(t, got, err)
					if !errors.Is(err, want) || answers != stopAt {
						t.Fatalf("the discovery that ended after %d of %d answers = %v, and it took %d", stopAt, whole, err, answers)
					}
				}
			})
		}
	}
}

func TestMarksDiscoveryOnlyReadsTheMarksStreamAtItsLeader(t *testing.T) {
	t.Parallel()
	f := newMarksFixture(t)
	f.putMarksKeys(t, "held.ses_held", "mark.ses_marked")
	var subscriptions []*nats.Subscription
	for _, subject := range []string{"$JS.API.>", "$KV.>"} {
		subscription, err := f.conn.SubscribeSync(subject)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = subscription.Unsubscribe() }()
		subscriptions = append(subscriptions, subscription)
	}
	if err := f.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	got, err := f.reader.Discover(t.Context(), native.MarkPosition{})
	wantDiscovery(t, got, err, marksTestID, 3, map[string]uint64{"ses_held": 3, "ses_marked": 3})
	got, err = f.reader.Discover(t.Context(), native.MarkPosition{StreamID: marksTestID, Seq: 2})
	wantDiscovery(t, got, err, marksTestID, 3, map[string]uint64{"ses_marked": 3})
	if err := f.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	sent := map[string]int{}
	for _, subscription := range subscriptions {
		pending, _, err := subscription.Pending()
		if err != nil {
			t.Fatal(err)
		}
		for range pending {
			msg, err := subscription.NextMsgWithContext(testnats.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			sent[msg.Subject]++
		}
	}
	if len(sent) != 2 || sent[discoveryInfo] == 0 || sent[discoveryGet] == 0 {
		t.Fatalf("the discovery sent %v, want only %s and %s", sent, discoveryInfo, discoveryGet)
	}
}
