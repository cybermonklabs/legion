//go:build natslive && markcheck_scaled

package markcheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

func ls11CaptureEvidence(t *testing.T, batch string, firstWrite, firstRead, commitWrite, commitRead int, terminal []byte) ([]testnats.Publish, []testnats.IngressPublish, []fanouttest.Exchange) {
	t.Helper()
	subjects := []string{ls11Prefix + "context.0.a", ls11Prefix + "authority.0.a", ls11Prefix + listenerwire.CheckpointKey(0)}
	headers := [][]byte{
		[]byte("NATS/1.0\r\nNats-Batch-Id: " + batch + "\r\nNats-Batch-Sequence: 1\r\n\r\n"),
		[]byte("NATS/1.0\r\nNats-Batch-Id: " + batch + "\r\nNats-Batch-Sequence: 2\r\n\r\n"),
		[]byte("NATS/1.0\r\nNats-Batch-Id: " + batch + "\r\nNats-Batch-Sequence: 3\r\nNats-Batch-Commit: 1\r\n\r\n"),
	}
	var raw []testnats.Publish
	var ingress []testnats.IngressPublish
	for i := range subjects {
		header, err := natsgo.DecodeHeadersMsg(headers[i])
		if err != nil {
			t.Fatal(err)
		}
		raw = append(raw, testnats.Publish{Subject: subjects[i], Header: headers[i]})
		ingress = append(ingress, testnats.IngressPublish{Server: "server", Client: 7, At: time.Date(2026, 12, 26, 0, 0, i, 0, time.UTC), Subject: subjects[i], Header: header, Data: []byte{byte(i), 0, 255}})
	}
	exchanges := []fanouttest.Exchange{
		{Subject: subjects[0], Header: headers[0], Data: ingress[0].Data, Wrote: firstWrite, Replies: []fanouttest.Reply{{Read: firstRead}}},
		{Subject: subjects[2], Header: headers[2], Data: ingress[2].Data, Wrote: commitWrite, Replies: []fanouttest.Reply{{Data: terminal, Read: commitRead}}},
	}
	return raw, ingress, exchanges
}

func TestLongStop11CaptureJoinsReplylessMembersByOrdinal(t *testing.T) {
	terminal := []byte(`{"error":{"code":400,"err_code":10077,"description":"maximum bytes exceeded"}}`)
	raw, ingress, exchanges := ls11CaptureEvidence(t, "01234567890123456789012345678901", 0, 1, 3, 4, terminal)
	joined, err := ls11JoinBatches(raw, ingress, exchanges)
	if err != nil {
		t.Fatal(err)
	}
	if len(joined) != 1 || len(joined[0].Entries) != 3 || joined[0].Entries[1].ExpectsReply || len(joined[0].Entries[1].Replies) != 0 || !bytes.Equal(joined[0].Entries[1].Data, []byte{1, 0, 255}) || !bytes.Equal(joined[0].Entries[2].Replies[0].Data, terminal) {
		t.Fatalf("complete candidate or replyless middle member was lost: %+v", joined)
	}
	if _, err := ls11JoinBatches(raw, ingress[:2], exchanges[:1]); err == nil {
		t.Fatal("accepted unaccounted forwarded commit")
	}
	if _, err := ls11JoinBatches(raw[:2], ingress[:2], exchanges[:1]); err == nil {
		t.Fatal("accepted an incomplete batch as an identical committed baseline")
	}
	if _, err := ls11JoinBatches(append(raw, raw[0]), ingress, exchanges); err == nil {
		t.Fatal("accepted duplicate raw ordinal")
	}
}

func TestLongStop11CaptureCorrelatesSingleMemberOutcomes(t *testing.T) {
	const batch = "01234567890123456789012345678901"
	refused := []byte(`{"error":{"code":400,"err_code":10077,"description":"maximum bytes exceeded"}}`)
	for _, commit := range []bool{false, true} {
		raw, ingress, exchanges := ls11CaptureEvidence(t, batch, 0, 1, 3, 4, refused)
		raw, ingress, exchanges = raw[:1], ingress[:1], exchanges[:1]
		exchanges[0].Replies[0].Data = refused
		if commit {
			raw[0].Header = bytes.Replace(raw[0].Header, []byte("\r\n\r\n"), []byte("\r\nNats-Batch-Commit: 1\r\n\r\n"), 1)
			header, err := natsgo.DecodeHeadersMsg(raw[0].Header)
			if err != nil {
				t.Fatal(err)
			}
			ingress[0].Header = header
			exchanges[0].Header = raw[0].Header
		}
		joined, err := ls11JoinBatches(raw, ingress, exchanges)
		if err != nil || len(joined) != 1 {
			t.Fatalf("single-member commit=%t: batches=%+v, error=%v", commit, joined, err)
		}
		if len(joined[0].FirstAnswers) != 1 || !bytes.Equal(joined[0].FirstAnswers[0].Data, refused) || (len(joined[0].CommitAnswers) == 1) != commit {
			t.Fatalf("single-member commit=%t lost its exact refusal: %+v", commit, joined[0])
		}
	}
}

func TestLongStop11CaptureCorrelatesOutOfOrderReplies(t *testing.T) {
	const a = "01234567890123456789012345678901"
	const b = "11234567890123456789012345678901"
	admitted := []byte(`{"stream":"KV_envoy_fanout","seq":9,"batch":"` + a + `","count":3}`)
	refused := []byte(`{"error":{"code":400,"err_code":10077,"description":"maximum bytes exceeded"}}`)
	rawA, ingressA, exchangesA := ls11CaptureEvidence(t, a, 0, 3, 5, 9, admitted)
	rawB, ingressB, exchangesB := ls11CaptureEvidence(t, b, 1, 2, 7, 8, refused)
	raw := []testnats.Publish{rawA[0], rawB[0], rawA[1], rawA[2], rawB[1], rawB[2]}
	ingress := []testnats.IngressPublish{ingressA[0], ingressB[0], ingressA[1], ingressA[2], ingressB[1], ingressB[2]}
	unrelated := fanouttest.Exchange{Subject: "notifications.envoy.mailbox.fence.0", Header: []byte("not a fanout header"), Data: refused}
	exchanges := []fanouttest.Exchange{unrelated, exchangesB[1], exchangesA[0], exchangesB[0], exchangesA[1]}
	joined, err := ls11JoinBatches(raw, ingress, exchanges)
	if err != nil {
		t.Fatal(err)
	}
	if len(joined) != 2 || joined[0].ID != a || joined[1].ID != b {
		t.Fatalf("wrong request batches: %+v", joined)
	}
	if !bytes.Equal(joined[0].CommitAnswers[0].Data, admitted) || !bytes.Equal(joined[1].CommitAnswers[0].Data, refused) {
		t.Fatalf("out-of-order refusal was attributed to another batch: %+v", joined)
	}
	if joined[0].Entries[0].Exchange.Replies[0].Read != 3 || joined[1].Entries[0].Exchange.Replies[0].Read != 2 || joined[0].Entries[2].Exchange.Replies[0].Read != 9 || joined[1].Entries[2].Exchange.Replies[0].Read != 8 {
		t.Fatalf("exact request/reply evidence was lost: %+v", joined)
	}
}

func TestLongStop11CaptureRejectsAmbiguousExchanges(t *testing.T) {
	const batch = "01234567890123456789012345678901"
	refused := []byte(`{"error":{"code":400,"err_code":10077,"description":"maximum bytes exceeded"}}`)
	for _, name := range []string{"duplicate request", "duplicate reply", "unanswered", "missing opening request", "header mismatch", "body mismatch", "replyless request", "unmatched request", "wrong batch", "wrong count", "transport status", "commit before opening reply", "member after commit", "different writer"} {
		t.Run(name, func(t *testing.T) {
			raw, ingress, exchanges := ls11CaptureEvidence(t, batch, 0, 1, 3, 4, refused)
			switch name {
			case "duplicate request":
				exchanges = append(exchanges, exchanges[1])
			case "duplicate reply":
				exchanges[1].Replies = append(exchanges[1].Replies, exchanges[1].Replies[0])
			case "unanswered":
				exchanges[1].Replies = nil
			case "missing opening request":
				exchanges = exchanges[1:]
			case "header mismatch":
				exchanges[1].Header = bytes.Replace(exchanges[1].Header, []byte("NATS/1.0"), []byte("NATS/1.0\r\nFuture: extra"), 1)
			case "body mismatch":
				exchanges[1].Data = []byte("another checkpoint")
			case "replyless request":
				exchanges = append(exchanges, fanouttest.Exchange{Subject: raw[1].Subject, Header: raw[1].Header, Data: ingress[1].Data, Wrote: 2, Replies: []fanouttest.Reply{{Read: 4}}})
			case "unmatched request":
				exchanges = append(exchanges, fanouttest.Exchange{Subject: ls11Prefix + "other", Header: raw[0].Header, Wrote: 2, Replies: []fanouttest.Reply{{Read: 4}}})
			case "wrong batch":
				exchanges[1].Replies[0].Data = []byte(`{"stream":"KV_envoy_fanout","seq":9,"batch":"another","count":3}`)
			case "wrong count":
				exchanges[1].Replies[0].Data = []byte(`{"stream":"KV_envoy_fanout","seq":9,"batch":"` + batch + `","count":2}`)
			case "transport status":
				exchanges[1].Replies[0].Status = "NATS/1.0 503"
				exchanges[1].Replies[0].Header = []byte("NATS/1.0 503\r\n\r\n")
			case "commit before opening reply":
				exchanges[1].Wrote = 1
			case "member after commit":
				header := bytes.Replace(raw[1].Header, []byte("Nats-Batch-Sequence: 2"), []byte("Nats-Batch-Sequence: 4"), 1)
				parsed, err := natsgo.DecodeHeadersMsg(header)
				if err != nil {
					t.Fatal(err)
				}
				raw = append(raw, testnats.Publish{Subject: ls11Prefix + "later", Header: header})
				ingress = append(ingress, testnats.IngressPublish{Server: "server", Client: 7, Subject: ls11Prefix + "later", Header: parsed})
			case "different writer":
				ingress[1].Client = 8
			}
			if _, err := ls11JoinBatches(raw, ingress, exchanges); err == nil {
				t.Fatal("accepted unresolved exchange evidence")
			}
		})
	}
}

func TestLongStop11CaptureAllowsOnlyRecordedNonceExpiry(t *testing.T) {
	at := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	marker := ls11Stored{Subject: ls11Prefix + "nonce.0.a", Sequence: 1, Header: []byte("NATS/1.0\r\nKV-Operation: PURGE\r\nNats-TTL: 1s\r\n\r\n"), Time: at}
	owner := ls11Stored{Subject: ls11Prefix + "owner.0", Sequence: 2, Data: []byte("owner"), Time: at}
	before := ls11Baseline{Leader: "leader", Config: []byte("{}"), State: ls11State{Last: 2}, Messages: []ls11Stored{marker, owner}}
	expiries, err := ls11Expiries(before)
	if err != nil || len(expiries) != 1 || !expiries[0].NoncePurge || !expiries[0].Deadline.Equal(at.Add(time.Second)) {
		t.Fatalf("actual marker expiry = %+v, %v", expiries, err)
	}
	after := before
	after.ServerTime = at.Add(time.Second)
	after.Messages = []ls11Stored{owner}
	if err := ls11OnlyNonceExpiry(before, after, expiries); err != nil {
		t.Fatal(err)
	}
	after.ServerTime = at
	if err := ls11OnlyNonceExpiry(before, after, expiries); err == nil {
		t.Fatal("accepted a vanished marker before its actual deadline")
	}
	after.ServerTime = at.Add(time.Second)
	after.Messages = nil
	if err := ls11OnlyNonceExpiry(before, after, expiries); err == nil {
		t.Fatal("accepted disappearance of a nonexpiring owner")
	}
}

func TestLongStop11CaptureManifestFixtures(t *testing.T) {
	dir, export := os.LookupEnv("LONGSTOP11_MANIFEST_FIXTURE_DIR")
	if export && (dir == "" || !filepath.IsAbs(dir)) {
		t.Fatal("LONGSTOP11_MANIFEST_FIXTURE_DIR must name an absolute directory")
	}
	var fixtures []struct {
		Name      string
		Manifest  json.RawMessage
		LiveState json.RawMessage
	}
	at := time.Date(2026, 12, 26, 7, 0, 0, 123456789, time.UTC)
	for _, deleted := range []struct {
		name, field string
		want        []uint64
	}{
		{"absent", "", nil},
		{"null", `,"deleted":null`, nil},
		{"empty", `,"deleted":[]`, []uint64{}},
		{"populated", `,"deleted":[1,2]`, []uint64{1, 2}},
	} {
		for _, lost := range []struct{ name, field string }{
			{"absent", ""},
			{"null", `,"lost":null`},
			{"empty", `,"lost":{}`},
			{"populated", `,"lost":{ "msgs" : [1,2], "bytes":9007199254740993, "future":{"label":"<loss> & retained", "items":[true,null,3]} }`},
		} {
			name := deleted.name + "-" + lost.name
			t.Run(name, func(t *testing.T) {
				rawState := json.RawMessage(`{"messages":1,"bytes":40,"first_seq":3,"last_seq":3,"first_ts":"2026-12-26T07:00:00.123456789Z","last_ts":"2026-12-26T07:00:00.123456789Z","num_deleted":2,"num_subjects":1` + deleted.field + lost.field + `}`)
				live := ls11Baseline{
					At: at, ServerTime: at, Leader: "server-0", Created: at,
					Config:   []byte(`{"name":"KV_envoy_fanout","max_bytes":1024}`),
					RawInfo:  []byte(`{"state":` + string(rawState) + `}`),
					Subjects: map[string]uint64{ls11Prefix + "owner.0": 1},
					Messages: []ls11Stored{{Subject: ls11Prefix + "owner.0", Sequence: 3, Header: []byte("NATS/1.0\r\nFuture: retained\r\n\r\n"), Data: []byte{0, 1, 255}, Time: at}},
				}
				if err := json.Unmarshal(rawState, &live.State); err != nil {
					t.Fatal(err)
				}
				var wantLost json.RawMessage
				switch lost.name {
				case "empty":
					wantLost = json.RawMessage(`{}`)
				case "populated":
					wantLost = json.RawMessage(`{"msgs":[1,2],"bytes":9007199254740993,"future":{"label":"\u003closs\u003e \u0026 retained","items":[true,null,3]}}`)
				}
				wantState := ls11State{Messages: 1, Bytes: 40, First: 3, Last: 3, FirstTime: at, LastTime: at, Deleted: deleted.want, NumDeleted: 2, NumSubjects: 1, Lost: wantLost}
				if !reflect.DeepEqual(live.State, wantState) {
					t.Fatalf("live-state decode = %+v; want %+v", live.State, wantState)
				}
				raw, err := json.MarshalIndent(ls11Manifest{Version: 1, Source: "deterministic-manifest-fixture", Room: 99, Before: live, After: live, SnapshotFile: "fanout.snapshot.json", Resolved: true}, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				var decoded ls11Manifest
				if err := json.Unmarshal(raw, &decoded); err != nil {
					t.Fatal(err)
				}
				if !ls11SameBaseline(decoded.Before, live) || !ls11SameBaseline(decoded.After, live) {
					t.Fatalf("indented capture manifest changed live state: decoded=%+v live=%+v", decoded.Before.State, live.State)
				}
				fixtures = append(fixtures, struct {
					Name      string
					Manifest  json.RawMessage
					LiveState json.RawMessage
				}{name, raw, rawState})
			})
		}
	}
	if t.Failed() || !export {
		return
	}
	if len(fixtures) != 16 {
		t.Fatal("fixture export requires all 16 deleted/lost cases; run the complete TestLongStop11CaptureManifestFixtures selector")
	}
	raw, err := json.MarshalIndent(fixtures, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(dir, "capture-manifests.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.Write(raw)
	if err := errors.Join(writeErr, file.Close()); err != nil {
		t.Fatal(err)
	}
}
