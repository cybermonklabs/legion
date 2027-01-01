//go:build natslive

package state

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	provision "github.com/cybermonklabs/legion/packages/envoy/internal/topology"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const (
	fanoutKeys         = "$KV." + native.FanoutBucket + "."
	storedOverhead     = 34
	revisionDigits     = 20
	requestInfoHeader  = "Nats-Request-Info"
	storeAccountLimits = "jetstream {\n  max_file_store: 2199023255552\n}\n"
)

func fanoutStore(t testing.TB) topology.Store {
	t.Helper()
	stores := topology.Declared()
	at := slices.IndexFunc(stores, func(store topology.Store) bool { return store.Name() == "KV_"+native.FanoutBucket })
	if at < 0 {
		t.Fatal("topology declares no bucket of fan-out")
	}
	return stores[at]
}

func startImporter(t *testing.T) (store, fanout *nats.Conn) {
	t.Helper()
	declared := fanoutStore(t)
	var exports, imports []string
	for _, subject := range append([]string{"$JS.API.INFO"}, natsgrant.Fanout().Publish...) {
		if subject == "$JS.API.INFO" || strings.HasPrefix(subject, fanoutKeys) || strings.HasSuffix(subject, "."+declared.Name()) {
			exports = append(exports, fmt.Sprintf("{ service: %q }", subject))
			imports = append(imports, fmt.Sprintf("{ service: { account: STORE, subject: %q } }", subject))
		}
	}
	cluster := testnats.StartClusterConfig(t, 3, storeAccountLimits+fmt.Sprintf(`accounts {
  STORE {
    jetstream: enabled
    users: [ { user: store, password: store } ]
    exports: [ %s ]
  }
  %s {
    users: [ { user: fanout, password: fanout } ]
    imports: [ %s ]
  }
}
no_auth_user: store
`, strings.Join(exports, ", "), strings.Repeat("F", topology.ImportingAccountNameMaxBytes), strings.Join(imports, ", ")))
	store = testnats.Connect(t, cluster.URL())
	t.Cleanup(store.Close)
	if _, err := provision.Apply(testnats.Context(t), store, []topology.Store{declared}); err != nil {
		t.Fatal(err)
	}
	fanout = testnats.Connect(t, cluster.URL(), nats.UserInfo("fanout", "fanout"))
	t.Cleanup(fanout.Close)
	return store, fanout
}

type storedForm struct {
	Subject string `json:"subject"`
	Seq     uint64 `json:"seq"`
	Header  []byte `json:"hdrs"`
	Body    []byte `json:"data"`
}

func (f storedForm) size() int { return storedOverhead + len(f.Subject) + len(f.Header) + len(f.Body) }

func TestTheLargestFormsReadBackUnchangedThroughOneImport(t *testing.T) {
	store, conn := startImporter(t)
	ctx := testnats.Context(t)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.KeyValue(native.FanoutBucket)
	if err != nil {
		t.Fatal(err)
	}
	wrapped, err := bus.WrapKeyValue(conn, kv)
	if err != nil {
		t.Fatal(err)
	}
	s := New(wrapped)
	crossings, err := store.SubscribeSync(fanoutKeys + ">")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}

	const slice = native.FanoutSlices - 1
	const ns = int64(9223372036854775807)
	const seq = uint64(native.JSONSequenceMax)
	session := strings.Repeat("s", native.NativeSessionIDMaxBytes)
	id, digest, identity := strings.Repeat("f", 32), strings.Repeat("f", 64), strings.Repeat("i", native.SessionStoreIDMaxBytes)
	key := func(made string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return made
	}
	encoded := func(body []byte, err error) []byte {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	ownerKey := key(native.FanoutOwnerKey(slice))
	standing := map[string]storedForm{}
	check := func(form, key string, body []byte, most int, answer Answer, err error) storedForm {
		t.Helper()
		if err != nil || answer.Outcome != Stored {
			t.Fatalf("%s: %+v, %v", form, answer, err)
		}
		request := encoded(json.Marshal(map[string]string{"last_by_subj": fanoutKeys + key}))
		reply, err := conn.RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET.KV_"+native.FanoutBucket, request)
		if err != nil {
			t.Fatalf("%s: read it back at the leader: %v", form, err)
		}
		var read struct {
			Message storedForm `json:"message"`
		}
		if err := json.Unmarshal(reply.Data, &read); err != nil {
			t.Fatal(err)
		}
		stored := read.Message
		if stored.Seq != answer.Seq || !bytes.Equal(stored.Body, body) {
			t.Fatalf("%s: read back another message than the one written at %d: %d with %d bytes", form, answer.Seq, stored.Seq, len(stored.Body))
		}
		if len(body) != most {
			t.Fatalf("%s: a body of %d bytes, want the largest, %d", form, len(body), most)
		}
		if bytes.Contains(stored.Header, []byte(requestInfoHeader)) {
			t.Fatalf("%s: the store keeps the line that the import added: %q", form, stored.Header)
		}
		crossed, err := crossings.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		added := len(requestInfoHeader+": \r\n") + len(crossed.Header.Get(requestInfoHeader))
		if crossed.Subject != stored.Subject || crossed.Header.Get(requestInfoHeader) == "" || added > topology.RequestInfoHeaderMaxBytes {
			t.Fatalf("%s: the import added %d bytes to %s, want 1 to %d", form, added, crossed.Subject, topology.RequestInfoHeaderMaxBytes)
		}
		t.Logf("%s: header %d, body %d, subject %d, overhead %d; the import added %d on the way", form, len(stored.Header), len(stored.Body), len(stored.Subject), storedOverhead, added)
		standing[key] = stored
		return stored
	}

	process := strings.Repeat(`"`, native.FanoutProcessMaxBytes)
	ownerBody := encoded(native.FanoutOwner{Process: process}.Encode())
	owner, answer, err := s.TakeOwner(ctx, slice, process, 0)
	check("first owner", ownerKey, ownerBody, native.FanoutOwnerMaxBytes, answer, err)
	owner, answer, err = s.TakeOwner(ctx, slice, process, owner.Revision)
	check("owner", ownerKey, ownerBody, native.FanoutOwnerMaxBytes, answer, err)
	if read, err := s.ReadOwner(ctx, slice); err != nil || read != owner {
		t.Fatalf("owner read back as %+v, %v", read, err)
	}

	list := &native.FanoutListEntry{LogSeq: seq, WriteID: id, FirstSeq: seq, WriteBefore: id, StoredAt: ns, LogID: identity, RecordsID: identity}
	row := native.FanoutRow{
		Copy: seq, Gap: true, StoredAt: ns, MailboxID: identity, MessageID: digest, LogID: identity, LogSeq: seq, LogTime: ns, Change: seq, FromChange: seq, FromListLogSeq: seq,
		List: list, PreviousList: list, RemovalSeq: seq, Steps: slices.Repeat([]uint64{seq}, native.FanoutStepsMax),
		SubagentBeforeList: &native.FanoutSubagentBeforeList{LogSeq: seq, StoredAt: ns}, ReadyOwed: &native.FanoutListID{LogSeq: seq, WriteID: id},
	}
	rowKey := key(native.FanoutRowKey(slice, session))
	for _, form := range []string{"first row", "row"} {
		answer, err = s.WriteRow(ctx, slice, session, row, standing[rowKey].Seq)
		check(form, rowKey, encoded(row.Encode()), native.FanoutRowMaxBytes, answer, err)
	}
	if read, _, err := s.ReadRow(ctx, slice, session); err != nil || !reflect.DeepEqual(read, row) {
		t.Fatalf("row read back as %+v, %v", read, err)
	}

	mark := native.FanoutBehind{
		LogID: identity, LogSeq: seq, LogAt: ns, List: json.RawMessage(`{"a":"` + strings.Repeat("l", native.SessionListMaxBytes-len(`{"a":""}`)) + `"}`),
		ListLogSeq: seq, ListLogID: identity, ListWriteID: id, ListCountFrom: seq, Change: seq, Reason: native.FanoutBehindRightsNotReadable,
		NewSession: &native.FanoutNewSession{LogFirst: seq}, OwesSince: native.JSONSequenceMax,
	}
	for i := range mark.NewSession.Counts {
		mark.NewSession.Counts[i] = native.FanoutNameCount{Count: seq, LastSeq: seq}
	}
	behindKey := key(native.FanoutBehindKey(slice, session))
	answer, err = s.WriteBehind(ctx, slice, session, mark, owner)
	behind := check("behind mark", behindKey, encoded(mark.Encode()), native.FanoutBehindMaxBytes, answer, err)
	if read, _, err := s.ReadBehind(ctx, slice, session); err != nil || !reflect.DeepEqual(read, mark) {
		t.Fatalf("behind mark read back as %+v, %v", read, err)
	}
	info, err := js.StreamInfo("KV_" + native.FanoutBucket)
	if err != nil {
		t.Fatal(err)
	}
	largest := len(behind.Header) - len(strconv.FormatUint(owner.Revision, 10)) + revisionDigits + topology.RequestInfoHeaderMaxBytes + len(behind.Body)
	if largest != int(info.Config.MaxMsgSize) {
		t.Fatalf("the largest behind mark takes %d bytes through an import, and the bucket takes %d", largest, info.Config.MaxMsgSize)
	}
	answer, err = s.EndBehind(ctx, slice, session, owner)
	check("end of a behind mark", behindKey, nil, 0, answer, err)

	place := native.FanoutPlace{
		LogID: identity, LogSeq: seq, LogAt: ns, LookSum: strings.Repeat("f", 16), LookSeq: seq, LookAt: ns,
		Began: &native.FanoutBegan{LogID: identity, LogSeq: seq}, MailboxID: identity, MailboxSeq: seq,
		NamedSeq: seq, NamedLogID: identity, NamedAt: ns, EmptyAt: ns, Stopped: &native.FanoutStop{Cause: native.FanoutStopHubRefused, Since: ns},
	}
	answer, err = s.WritePlace(ctx, slice, place, owner)
	check("place", key(native.FanoutPlaceKey(slice)), encoded(place.Encode()), native.FanoutPlaceMaxBytes, answer, err)
	if read, _, err := s.ReadPlace(ctx, slice); err != nil || !reflect.DeepEqual(read, place) {
		t.Fatalf("place read back as %+v, %v", read, err)
	}

	signKey := key(native.FanoutSignKey(slice))
	byTime := native.FanoutSign{Store: identity, Bucket: identity, Seq: seq, StoredAt: seq}
	byDigest, byWriteID, byLook := byTime, byTime, byTime
	byDigest.PublicationDigest, byWriteID.WriteID = digest, id
	byLook.LookSum, byLook.LookSeq, byLook.LookAt = place.LookSum, seq, seq
	timeMax := native.FanoutSignMaxBytes - len(`,"look_sum":"","look_seq":"","look_at":""`) - 3*16
	for _, sign := range []struct {
		name string
		note native.FanoutSign
		max  int
	}{
		{"sign note of the stored place", byLook, native.FanoutSignMaxBytes},
		{"sign note of a copy or a log message", byDigest, timeMax + len(`,"publication_digest":""`) + len(digest)},
		{"sign note of a row's entry", byWriteID, timeMax + len(`,"write_id":""`) + len(id)},
		{"sign note of a stored time alone", byTime, timeMax},
	} {
		body := encoded(sign.note.Encode())
		answer, err = s.write(ctx, write{key: signKey, condition: ownerKey, revision: owner.Revision, body: body})
		check(sign.name, signKey, body, sign.max, answer, err)
	}

	loss := encoded(native.FanoutLoss{Value: id, Before: id, Through: seq, At: seq, StreamID: strings.Repeat("s", native.StreamIDMaxBytes)}.Encode())
	for _, lost := range []string{native.FanoutLossStoreLog, native.FanoutLossStoreMailboxes} {
		lossKey := key(native.FanoutLossKey(lost))
		for _, form := range []string{"first loss of ", "loss of "} {
			answer, err = s.write(ctx, write{key: lossKey, condition: lossKey, revision: standing[lossKey].Seq, body: loss})
			check(form+lost, lossKey, loss, native.FanoutLossMaxBytes, answer, err)
		}
	}

	var total int
	for _, form := range standing {
		total += form.size()
	}
	if info, err = js.StreamInfo("KV_" + native.FanoutBucket); err != nil || info.State.Bytes != uint64(total) {
		t.Fatalf("the bucket holds %d bytes, %v; its %d keys take %d with %d of overhead each", info.State.Bytes, err, len(standing), total, storedOverhead)
	}
}
