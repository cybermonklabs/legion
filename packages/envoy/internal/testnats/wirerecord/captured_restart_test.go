//go:build unix

package wirerecord_test

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats/wirerecord"
)

type capturedStores struct {
	Envoy   wirerecord.StoreSnapshot `json:"envoy"`
	Catchup wirerecord.StoreSnapshot `json:"catchup"`
}

type capturedRestart struct {
	before, base, head capturedStores
	starts             wirerecord.StoreStarts
}

// These files are the complete JSON outputs from the B1 capture at 7c8dae165d8a, run
// 20261213T074726Z-7c8dae165d8a-b974. Keeping the leader response beside both restart transcripts
// makes each control change one observed input, rather than inventing a storage or publication.
func loadCapturedRestart(t *testing.T) capturedRestart {
	t.Helper()
	return loadCapturedRestartFrom(t, "capture-20261213-b1")
}

func loadCapturedRestartFrom(t *testing.T, dir string) capturedRestart {
	t.Helper()
	read := func(name string, into any) {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("testdata", dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, into); err != nil {
			t.Fatalf("decode %s: %v", name, err)
		}
	}
	var r capturedRestart
	read("x0.json", &r.before)
	read("xb.json", &r.base)
	read("x1.json", &r.head)
	read("base-restart.raw.json", &r.starts.Base)
	read("restart.raw.json", &r.starts.Head)
	var announcements struct {
		HeadCommit string `json:"head_commit"`
		wirerecord.LeaderReads
	}
	read("announcements.json", &announcements)
	r.starts.HeadCommit = announcements.HeadCommit
	r.starts.Reads = announcements.LeaderReads
	if _, err := os.Stat(filepath.Join("testdata", dir, "stored.json")); err == nil {
		read("stored.json", &r.starts.Stored)
	}
	return r
}

func (r capturedRestart) compare() []wirerecord.Difference {
	return wirerecord.CompareStore(r.before.Envoy, r.base.Envoy, r.head.Envoy, r.starts)
}

func capturedNotifications(t *testing.T, store wirerecord.StoreSnapshot) jetstream.StreamInfo {
	t.Helper()
	for _, stream := range store.Streams {
		if stream.Name == "ENVOY_NOTIFICATIONS" {
			var info jetstream.StreamInfo
			if err := json.Unmarshal(stream.Info, &info); err != nil {
				t.Fatal(err)
			}
			return info
		}
	}
	t.Fatal("the captured store holds no ENVOY_NOTIFICATIONS")
	return jetstream.StreamInfo{}
}

func TestCompareStoreAccountsTheCapturedAnnouncement(t *testing.T) {
	t.Parallel()
	r := loadCapturedRestart(t)
	before, after := capturedNotifications(t, r.base.Envoy), capturedNotifications(t, r.head.Envoy)
	if before.State.NumSubjects != 10 || after.State.NumSubjects != before.State.NumSubjects {
		t.Fatalf("the real capture's subject count changed: xb=%d, x1=%d", before.State.NumSubjects, after.State.NumSubjects)
	}
	if before.State.LastSeq != 16 || after.State.LastSeq != 17 || after.State.Msgs-before.State.Msgs != 1 {
		t.Fatalf("the real capture must add one announcement at sequence 17: xb=%+v, x1=%+v", before.State, after.State)
	}
	if differences := r.compare(); len(differences) != 0 {
		t.Fatalf("the captured envoy restart differs: %v", differences)
	}
}

func TestCompareStoreDoesNotAccountAnAnnouncementInAnUnchangedStore(t *testing.T) {
	t.Parallel()
	r := loadCapturedRestart(t)
	r.starts.Reads.Reads = nil
	if before, after := capturedNotifications(t, r.base.Catchup), capturedNotifications(t, r.head.Catchup); before.State.LastSeq != 0 || after.State.LastSeq != 0 {
		t.Fatalf("the captured catch-up stream unexpectedly grew: xb=%+v, x1=%+v", before.State, after.State)
	}
	if differences := wirerecord.CompareStore(r.before.Catchup, r.base.Catchup, r.head.Catchup, r.starts); len(differences) != 0 {
		t.Fatalf("an announcement published to another store was accounted here: %v", differences)
	}
}

func TestCompareStoreKeepsAnUnchangedStoresOtherFieldsStrict(t *testing.T) {
	t.Parallel()
	r := loadCapturedRestart(t)
	r.starts.Reads.Reads = nil
	head := moved(t, r.head.Catchup, "", "state.bytes", 1)
	if differences := wirerecord.CompareStore(r.before.Catchup, r.base.Catchup, head, r.starts); !hasDifference(differences, notifications, "state.bytes") || hasDifference(differences, notifications, "does not account") {
		t.Fatalf("an unchanged stream must be compared strictly without accounting: %v", differences)
	}
}

func editCapturedJSON(t *testing.T, raw json.RawMessage, edit func(map[string]any)) json.RawMessage {
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatal(err)
	}
	edit(object)
	result, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestCompareStoreCapturedAnnouncementControls(t *testing.T) {
	t.Parallel()
	const listener = "consumer ENVOY_NOTIFICATIONS/listener-wire-capture"
	for _, row := range []struct {
		name, where, what string
		change            func(*testing.T, *capturedRestart)
	}{
		{"one byte too many", notifications, "state.bytes", func(t *testing.T, r *capturedRestart) {
			r.head.Envoy = moved(t, r.head.Envoy, "", "state.bytes", 1)
		}},
		{"one byte too few", notifications, "state.bytes", func(t *testing.T, r *capturedRestart) {
			r.head.Envoy = moved(t, r.head.Envoy, "", "state.bytes", -1)
		}},
		{"size computed with the headerless form", notifications, "state.bytes", func(t *testing.T, r *capturedRestart) {
			var response struct {
				Message struct {
					Header []byte `json:"hdrs"`
				} `json:"message"`
			}
			if err := json.Unmarshal(r.starts.Reads.Reads[0].Response, &response); err != nil || len(response.Message.Header) == 0 {
				t.Fatalf("the real leader read must be headered: %v", err)
			}
			r.head.Envoy = moved(t, r.head.Envoy, "", "state.bytes", -int64(4+len(response.Message.Header)))
		}},
		{"memory storage", notifications, "Memory storage", func(t *testing.T, r *capturedRestart) {
			for i, stream := range r.head.Envoy.Streams {
				if stream.Name == "ENVOY_NOTIFICATIONS" {
					r.head.Envoy.Streams[i].Info = editCapturedJSON(t, stream.Info, func(info map[string]any) { info["config"].(map[string]any)["storage"] = "memory" })
				}
			}
		}},
		{"another INFO server version", notifications, `nats-server "2.15.0"`, func(_ *testing.T, r *capturedRestart) {
			r.starts.Reads.ServerVersion = "2.15.0"
		}},
		{"grown stream without a leader read", notifications, "no leader read of sequence 17", func(_ *testing.T, r *capturedRestart) {
			r.starts.Reads.Reads = nil
		}},
		{"leader read finds another subject", notifications, "is not the publication", func(t *testing.T, r *capturedRestart) {
			r.starts.Reads.Reads[0].Response = editCapturedJSON(t, r.starts.Reads.Reads[0].Response, func(response map[string]any) {
				response["message"].(map[string]any)["subject"] = "notifications.team.extra"
			})
		}},
		{"leader read finds another payload", notifications, "is not the publication", func(t *testing.T, r *capturedRestart) {
			r.starts.Reads.Reads[0].Response = editCapturedJSON(t, r.starts.Reads.Reads[0].Response, func(response map[string]any) {
				response["message"].(map[string]any)["data"] = base64.StdEncoding.EncodeToString([]byte("another message"))
			})
		}},
		{"read is not the first sequence after xb", notifications, "no leader read of sequence 17", func(_ *testing.T, r *capturedRestart) {
			r.starts.Reads.Reads[0].Request = json.RawMessage(`{"seq":18}`)
		}},
		{"another stored message", notifications, "state.messages", func(t *testing.T, r *capturedRestart) {
			r.head.Envoy = moved(t, r.head.Envoy, "", "state.messages", 1)
			r.head.Envoy = moved(t, r.head.Envoy, "", "state.last_seq", 1)
		}},
		{"event id names another commit", notifications, "names no head commit", func(_ *testing.T, r *capturedRestart) {
			r.starts.HeadCommit = strings.Repeat("a", 40)
		}},
		{"a second head commit announcement", notifications, "announced its commit 2 times", func(t *testing.T, r *capturedRestart) {
			operations := r.starts.Head.Programs["envoy-dispatch"]
			for _, operation := range operations {
				if operation.Direction == "client" && operation.Subject == announcedSubject {
					operation.Payload = strings.ReplaceAll(operation.Payload, "dispatch-server-started-"+r.starts.HeadCommit+"-2", "dispatch-server-started-"+r.starts.HeadCommit+"-3")
					r.starts.Head.Programs["envoy-dispatch"] = append(operations, operation)
					return
				}
			}
			t.Fatal("the real head restart holds no announcement publication")
		}},
		{"the base restart publishes too", notifications, "base restart's transcript holds a publication", func(_ *testing.T, r *capturedRestart) {
			r.starts.Base = r.starts.Head
		}},
		{"consumer delivered beyond the count", listener, "delivered.stream_seq", func(t *testing.T, r *capturedRestart) {
			r.head.Envoy = moved(t, r.head.Envoy, "listener-wire-capture", "delivered.stream_seq", 1)
		}},
		{"consumer delivered less than the count", listener, "delivered.consumer_seq", func(t *testing.T, r *capturedRestart) {
			r.head.Envoy = moved(t, r.head.Envoy, "listener-wire-capture", "delivered.consumer_seq", -1)
		}},
		{"consumer ack floor regresses", listener, "ack_floor.stream_seq", func(t *testing.T, r *capturedRestart) {
			r.head.Envoy = moved(t, r.head.Envoy, "listener-wire-capture", "ack_floor.stream_seq", -1)
		}},
		{"consumer ack floor advances beyond the count", listener, "ack_floor.consumer_seq", func(t *testing.T, r *capturedRestart) {
			r.head.Envoy = moved(t, r.head.Envoy, "listener-wire-capture", "ack_floor.consumer_seq", 1)
		}},
		{"no matching transcript ACK", listener, "delivered.stream_seq", func(t *testing.T, r *capturedRestart) {
			for program, operations := range r.starts.Head.Programs {
				r.starts.Head.Programs[program] = slices.DeleteFunc(operations, func(operation wirerecord.Operation) bool {
					return operation.Direction == "client" && operation.Payload == "+ACK" && strings.HasPrefix(operation.Subject, "$JS.ACK.ENVOY_NOTIFICATIONS.listener-wire-capture.1.17.")
				})
			}
		}},
		{"pending grows on a nonmatching consumer", "consumer ENVOY_NOTIFICATIONS/s-ses_wire_holder", "num_pending", func(t *testing.T, r *capturedRestart) {
			r.head.Envoy = moved(t, r.head.Envoy, "s-ses_wire_holder", "num_pending", 1)
		}},
		{"subject count changes", notifications, "state.num_subjects", func(t *testing.T, r *capturedRestart) {
			r.head.Envoy = moved(t, r.head.Envoy, "", "state.num_subjects", 1)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := loadCapturedRestart(t)
			if differences := r.compare(); len(differences) != 0 {
				t.Fatalf("the unchanged captured fixture differs: %v", differences)
			}
			row.change(t, &r)
			if differences := r.compare(); !hasDifference(differences, row.where, row.what) {
				t.Fatalf("%s compared as %v, want %s: %s", row.name, differences, row.where, row.what)
			}
		})
	}
}
