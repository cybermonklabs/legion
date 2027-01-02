package topology_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const identityField = "metadata." + bus.StreamIDMetadataKey

type identityHub struct {
	conn *nats.Conn
	js   nats.JetStreamContext
	row  topology.Store
}

func TestAStoresIdentity(t *testing.T) {
	t.Parallel()
	h := startIdentityHub(t, withBucket(rowNamed(t, "KV_"+topology.PrivateProjectsBucket), func(c *nats.KeyValueConfig) { c.Replicas = 1 }))
	h.run(t, []identityCase{
		{"IsMadeWithTheStoreAndKeptByTheNextApply", h.madeAndKept},
		{"IsMadeByCreateOnly", h.madeByCreateOnly},
		{"StaysThroughAnUpdateOfAnotherSetting", h.staysThroughAnUpdate},
		{"IsNewForAStoreMadeAgain", h.newForAStoreMadeAgain},
		{"IsGivenToAStoreThatHoldsNone", h.givenToAStoreThatHoldsNone},
		{"IsGivenBesideTheKeysAndTheirMarker", h.givenBesideTheKeys},
		{"IsNewWhereAnOlderStepRemovedIt", h.newWhereItWasRemoved},
		{"IsTheFirstMakersWhereTwoAppliesCreateAtOnce", h.theFirstMakers},
		{"IsTheLastOneWhereTwoAppliesGiveItAtOnce", h.theLastOneGiven},
		{"StaysWithTheRecoveryKeysAndNoOtherUndeclaredOne", h.staysWithTheRecoveryKeys},
		{"ComesBackWithARestoredSnapshot", h.comesBackWithASnapshot},
		{"IsNoneThatAnOlderConfigurationHolds", h.noneOfAnOlderConfiguration},
		{"IsGivenOnceItsLeaderHasLedForAMinute", h.givenUnderASettledLeader},
		{"NeedsNoSettledLeaderWhereNothingDiffers", h.needsNoSettledLeader},
	})
}

// Every store that adopts an identity is given it by a settled leader alone, and ENVOY_NOTIFICATIONS stands
// here for those beside envoy_private_projects. The breaks it catches are a second identity for a store that
// has one, and a wait before a change that gives none.
func TestTheNotificationStreamsIdentity(t *testing.T) {
	t.Parallel()
	row := withStream(rowNamed(t, topology.Stream), func(c *nats.StreamConfig) { c.Replicas, c.MaxBytes = 1, 1<<20 })
	row.Consumers, row.HeldSubjects = nil, nil
	h := startIdentityHub(t, row)
	h.run(t, []identityCase{
		{"IsNotGivenUnderAnUnsettledLeader", h.notGivenUnderAnUnsettledLeader},
		{"IsGivenOnceItsLeaderHasLedForAMinute", h.givenUnderASettledLeader},
		{"StaysWhereALeaderThatHasJustComeBackHoldsNone", h.staysWhereAnAnswerHoldsNone},
		{"NeedsNoSettledLeaderForAnotherSetting", h.needsNoSettledLeaderForAnotherSetting},
	})
}

type identityCase struct {
	name string
	run  func(*testing.T)
}

func startIdentityHub(t *testing.T, row topology.Store) *identityHub {
	t.Helper()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	return &identityHub{conn: conn, js: js, row: row}
}

func (h *identityHub) run(t *testing.T, cases []identityCase) {
	t.Helper()
	for _, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			if err := h.js.DeleteStream(h.row.Name()); err != nil && !errors.Is(err, nats.ErrStreamNotFound) {
				t.Fatalf("clear %s: %v", h.row.Name(), err)
			}
			row.run(t)
		})
	}
}

func TestEachOfFanoutsStoresKeepsAnIdentityOfItsOwn(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	rows, liveness := "KV_"+native.FanoutBucket, "KV_"+topology.FanoutLivenessBucket
	stores := []topology.Store{rowNamed(t, rows), rowNamed(t, liveness)}
	h.applied(t, stores)
	made := h.stream(t, rows).Metadata[bus.StreamIDMetadataKey]
	if made == "" {
		t.Fatal("apply gave the store of fan-out's rows no identity")
	}
	if changes := h.applied(t, stores); len(changes) > 0 {
		t.Fatalf("the second apply changed %v, want nothing", changes)
	}
	if kept := h.stream(t, rows).Metadata[bus.StreamIDMetadataKey]; kept != made {
		t.Fatalf("the second apply changed the identity of fan-out's rows from %s to %s", made, kept)
	}
	if given := h.stream(t, liveness).Metadata[bus.StreamIDMetadataKey]; given == "" || given == made {
		t.Fatalf("apply gave fan-out's liveness store the identity %q beside the rows' %s, want one of its own", given, made)
	}
}

func (h *identityHub) applyOn(t *testing.T, conn reconcile.Requester) []changeKey {
	t.Helper()
	changes, err := reconcile.Apply(testwait.Context(t), conn, []topology.Store{h.row}, reconcile.Options{MakeMissing: true})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	return changeKeys(changes)
}

func (h *identityHub) apply(t *testing.T, want ...changeKey) {
	t.Helper()
	if got := h.applyOn(t, h.conn); !slices.Equal(got, want) {
		t.Fatalf("Apply changed %v, want %v", got, want)
	}
	if left := h.differences(t); len(left) > 0 {
		t.Fatalf("after Apply Check finds %v, want nothing", left)
	}
}

func (h *identityHub) differences(t *testing.T) []changeKey {
	t.Helper()
	differences, err := reconcile.Check(testwait.Context(t), h.conn, []topology.Store{h.row}, reconcile.Options{})
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	return differenceKeys(differences)
}

func (h *identityHub) changed(field string) changeKey {
	return changeKey{stream: h.row.Name(), field: field}
}

func (h *identityHub) info(t *testing.T) *nats.StreamInfo {
	t.Helper()
	info, err := h.js.StreamInfo(h.row.Name())
	if err != nil {
		t.Fatalf("read %s: %v", h.row.Name(), err)
	}
	return info
}

func (h *identityHub) identity(t *testing.T) string {
	t.Helper()
	info := h.info(t)
	identity := info.Config.Metadata[bus.StreamIDMetadataKey]
	if identity == "" {
		t.Fatalf("%s holds the metadata %v, want an identity", h.row.Name(), info.Config.Metadata)
	}
	return identity
}

func (h *identityHub) makeWithout(t *testing.T) {
	t.Helper()
	config := h.row.Config()
	if _, err := h.js.AddStream(&config); err != nil {
		t.Fatalf("make %s without an identity: %v", config.Name, err)
	}
	if held := h.info(t).Config.Metadata[bus.StreamIDMetadataKey]; held != "" {
		t.Fatalf("the row's own configuration made %s with the identity %s, want none", config.Name, held)
	}
}

func (h *identityHub) put(t *testing.T, key string) {
	t.Helper()
	if _, err := h.js.Publish("$KV."+h.row.Bucket.Bucket+"."+key, []byte("private")); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
}

func (h *identityHub) remove(t *testing.T) {
	t.Helper()
	if err := h.js.DeleteStream(h.row.Name()); err != nil {
		t.Fatalf("delete %s: %v", h.row.Name(), err)
	}
}

func (h *identityHub) madeAndKept(t *testing.T) {
	h.apply(t, h.changed(""))
	made := h.identity(t)
	var replies []recordedReply
	if changed := h.applyOn(t, rememberReplies(h.conn, &replies)); len(changed) > 0 {
		t.Fatalf("the second Apply changed %v, want nothing", changed)
	}
	for _, reply := range replies {
		if !strings.HasPrefix(reply.subject, "$JS.API.STREAM.INFO.") {
			t.Fatalf("the second Apply sent %s, want reads alone", reply.subject)
		}
	}
	if kept := h.identity(t); kept != made {
		t.Fatalf("the second Apply changed the identity from %s to %s", made, kept)
	}
}

func (h *identityHub) madeByCreateOnly(t *testing.T) {
	changes, differences, err := reconcile.CreateOnly(testwait.Context(t), h.conn, h.row)
	if err != nil || len(differences) > 0 || !slices.Equal(changeKeys(changes), []changeKey{h.changed("")}) {
		t.Fatalf("CreateOnly made %v and found %v (%v), want the store made as declared", changes, differences, err)
	}
	h.identity(t)
	if left := h.differences(t); len(left) > 0 {
		t.Fatalf("after CreateOnly Check finds %v, want nothing", left)
	}
}

func (h *identityHub) staysThroughAnUpdate(t *testing.T) {
	h.apply(t, h.changed(""))
	h.put(t, "PRIV")
	made := h.identity(t)
	config := h.info(t).Config
	config.AllowDirect = false
	testnats.UpdateStream(t, h.js, config)
	h.apply(t, h.changed("allow_direct"))
	if kept := h.identity(t); kept != made {
		t.Fatalf("an update of allow_direct changed the identity from %s to %s", made, kept)
	}
	if stored := h.info(t).State.Msgs; stored != 1 {
		t.Fatalf("after the update the store holds %d entries, want 1", stored)
	}
}

func (h *identityHub) newForAStoreMadeAgain(t *testing.T) {
	h.apply(t, h.changed(""))
	first := h.identity(t)
	h.remove(t)
	h.apply(t, h.changed(""))
	if second := h.identity(t); second == first {
		t.Fatalf("the store made again holds the identity %s of the one it replaced", second)
	}
}

func (h *identityHub) givenToAStoreThatHoldsNone(t *testing.T) {
	h.makeWithout(t)
	h.put(t, "PRIV")
	before := h.info(t)
	const fresh = "a fresh identity"
	name := h.row.Name()
	found, err := reconcile.Check(testwait.Context(t), h.conn, []topology.Store{h.row}, reconcile.Options{})
	if want := []reconcile.Difference{{Stream: name, Field: identityField, Declared: fresh, Deployed: "absent"}}; err != nil || !slices.Equal(found, want) {
		t.Fatalf("Check finds %v (%v), want %v", found, err, want)
	}
	changes, err := reconcile.Apply(testwait.Context(t), h.conn, []topology.Store{h.row}, reconcile.Options{MakeMissing: true})
	if want := []reconcile.Change{{Stream: name, Field: identityField, From: "absent", To: fresh}}; err != nil || !slices.Equal(changes, want) {
		t.Fatalf("Apply made the changes %v (%v), want %v", changes, err, want)
	}
	first, after := h.identity(t), h.info(t)
	if !after.Created.Equal(before.Created) || after.State.Msgs != 1 {
		t.Fatalf("after Apply the store was created at %s and holds %d entries, want %s and 1", after.Created, after.State.Msgs, before.Created)
	}
	h.remove(t)
	h.makeWithout(t)
	h.apply(t, h.changed(identityField))
	if second := h.identity(t); second == first {
		t.Fatalf("the store made again without an identity was given %s, the one of the store it replaced", second)
	}
}

func (h *identityHub) givenBesideTheKeys(t *testing.T) {
	h.makeWithout(t)
	kv, err := h.js.KeyValue(h.row.Bucket.Bucket)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"PRIV", "OPEN", bus.PrivateProjectsSyncedKey} {
		if _, err := kv.PutString(key, "written before the identity"); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	if err := kv.Delete("OPEN"); err != nil {
		t.Fatalf("delete OPEN: %v", err)
	}
	before, last := h.entries(t)
	if len(before) != 3 || len(before[2].Header) == 0 {
		t.Fatalf("the store holds %v, want a key, the marker and a deleted key with its header", before)
	}
	h.apply(t, h.changed(identityField))
	after, lastAfter := h.entries(t)
	if !reflect.DeepEqual(after, before) || lastAfter != last {
		t.Fatalf("after Apply the store holds %v up to %d, want %v up to %d", after, lastAfter, before, last)
	}
}

func (h *identityHub) entries(t *testing.T) ([]nats.RawStreamMsg, uint64) {
	t.Helper()
	state := h.info(t).State
	var entries []nats.RawStreamMsg
	for sequence := state.FirstSeq; sequence <= state.LastSeq; sequence++ {
		entry, err := h.js.GetMsg(h.row.Name(), sequence)
		if errors.Is(err, nats.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatalf("read entry %d of %s: %v", sequence, h.row.Name(), err)
		}
		entries = append(entries, *entry)
	}
	return entries, state.LastSeq
}

func (h *identityHub) newWhereItWasRemoved(t *testing.T) {
	h.makeWithout(t)
	h.apply(t, h.changed(identityField))
	first := h.identity(t)
	config := h.info(t).Config
	delete(config.Metadata, bus.StreamIDMetadataKey)
	testnats.UpdateStream(t, h.js, config)
	h.apply(t, h.changed(identityField))
	if second := h.identity(t); second == first {
		t.Fatalf("the store was given %s again, the identity it held before", second)
	}
}

func (h *identityHub) afterFirstRead(run func()) requestFunc {
	read := false
	return func(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
		reply, err := h.conn.RequestWithContext(ctx, subject, body)
		if !read && subject == "$JS.API.STREAM.INFO."+h.row.Name() {
			read = true
			run()
		}
		return reply, err
	}
}

func (h *identityHub) theFirstMakers(t *testing.T) {
	var first string
	changed := h.applyOn(t, h.afterFirstRead(func() {
		h.apply(t, h.changed(""))
		h.put(t, "PRIV")
		first = h.identity(t)
	}))
	if len(changed) > 0 {
		t.Fatalf("the second Apply changed %v, want nothing", changed)
	}
	if held := h.identity(t); held != first {
		t.Fatalf("the store holds the identity %s, want the first maker's %s", held, first)
	}
	if stored := h.info(t).State.Msgs; stored != 1 {
		t.Fatalf("after both applies the store holds %d entries, want 1", stored)
	}
}

func (h *identityHub) theLastOneGiven(t *testing.T) {
	h.makeWithout(t)
	want := []changeKey{h.changed(identityField)}
	var first string
	changed := h.applyOn(t, h.afterFirstRead(func() {
		h.apply(t, want...)
		first = h.identity(t)
	}))
	last := h.identity(t)
	if !slices.Equal(changed, want) || last == first {
		t.Fatalf("the last Apply changed %v and left the identity %s, want %v and another than the first one's %s", changed, last, want, first)
	}
	h.apply(t)
	if kept := h.identity(t); kept != last {
		t.Fatalf("the next Apply changed the identity from %s to %s", last, kept)
	}
}

func (h *identityHub) besideItsStamps(metadata map[string]string) map[string]string {
	held := bus.OwnMetadata(h.row.Config().Metadata, len(metadata))
	maps.Copy(held, metadata)
	return held
}

func (h *identityHub) staysWithTheRecoveryKeys(t *testing.T) {
	h.apply(t, h.changed(""))
	recovered := map[string]string{
		bus.StreamIDMetadataKey:  "recovered-store",
		"envoy_recovery.before":  h.identity(t),
		"envoy_recovery.through": "7",
	}
	config := h.info(t).Config
	maps.Copy(config.Metadata, recovered)
	config.Metadata["envoy.test.undeclared"] = "set"
	testnats.UpdateStream(t, h.js, config)
	want := []changeKey{h.changed("metadata.envoy.test.undeclared")}
	if found := h.differences(t); !slices.Equal(found, want) {
		t.Fatalf("Check finds %v, want %v", found, want)
	}
	h.apply(t, want...)
	if held, kept := bus.OwnMetadata(h.info(t).Config.Metadata, 0), h.besideItsStamps(recovered); !maps.Equal(held, kept) {
		t.Fatalf("after Apply the store holds the metadata %v, want %v", held, kept)
	}
}

func (h *identityHub) comesBackWithASnapshot(t *testing.T) {
	h.apply(t, h.changed(""))
	h.put(t, "PRIV")
	made := h.identity(t)
	snapshot, err := testnats.SnapshotStream(testwait.Context(t), h.conn, h.row.Name())
	if err != nil {
		t.Fatal(err)
	}
	h.remove(t)
	if err := testnats.RestoreStream(testwait.Context(t), h.conn, h.row.Name(), snapshot); err != nil {
		t.Fatal(err)
	}
	h.apply(t)
	if restored := h.identity(t); restored != made {
		t.Fatalf("the restored store holds the identity %s, want the snapshot's %s", restored, made)
	}
}

type infoAnswer func(t *testing.T, answer map[string]any)

func (h *identityHub) answering(t *testing.T, answers ...infoAnswer) requestFunc {
	return func(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
		reply, err := h.conn.RequestWithContext(ctx, subject, body)
		if err != nil || subject != "$JS.API.STREAM.INFO."+h.row.Name() || len(answers) == 0 {
			return reply, err
		}
		change := answers[0]
		answers = answers[1:]
		return changedAnswer(t, subject, reply, change)
	}
}

func changedAnswer(t *testing.T, subject string, reply *nats.Msg, change infoAnswer) (*nats.Msg, error) {
	t.Helper()
	var answer map[string]any
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		t.Errorf("decode the answer on %s: %v", subject, err)
		return reply, nil
	}
	change(t, answer)
	data, err := json.Marshal(answer)
	return &nats.Msg{Subject: subject, Data: data}, err
}

// underSettledLeaders answers each read of a stream as if its leader had led for a minute, which a hub that
// has just started cannot answer itself. Each stream that is read has to stand.
func underSettledLeaders(t *testing.T, conn reconcile.Requester) requestFunc {
	return func(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
		reply, err := conn.RequestWithContext(ctx, subject, body)
		if err != nil || !strings.HasPrefix(subject, "$JS.API.STREAM.INFO.") {
			return reply, err
		}
		return changedAnswer(t, subject, reply, fromLeaderOf(time.Minute))
	}
}

func fromNoLeader(_ *testing.T, answer map[string]any) {
	answer["cluster"] = map[string]any{"name": "hub", "replicas": []any{map[string]any{"name": "other"}}}
}

func fromLeaderOf(term time.Duration) infoAnswer {
	return func(t *testing.T, answer map[string]any) {
		now, err := time.Parse(time.RFC3339Nano, answer["ts"].(string))
		if err != nil {
			t.Errorf("the answer's time: %v", err)
		}
		answer["cluster"].(map[string]any)["leader_since"] = now.Add(-term)
	}
}

func notFound(_ *testing.T, answer map[string]any) {
	clear(answer)
	answer["error"] = map[string]any{"code": 404, "err_code": 10059, "description": "stream not found"}
}

func holdingNone(_ *testing.T, answer map[string]any) {
	delete(answer["config"].(map[string]any)["metadata"].(map[string]any), bus.StreamIDMetadataKey)
}

func inTurn(changes ...infoAnswer) infoAnswer {
	return func(t *testing.T, answer map[string]any) {
		for _, change := range changes {
			change(t, answer)
		}
	}
}

func (h *identityHub) requireAnotherRunAsked(t *testing.T, conn requestFunc) requestFunc {
	t.Helper()
	var replies []recordedReply
	remembering := rememberReplies(conn, &replies)
	changes, err := reconcile.Apply(testwait.Context(t), remembering, []topology.Store{h.row}, reconcile.Options{MakeMissing: true})
	if !reconcile.IsMomentary(err) || len(changes) > 0 {
		t.Fatalf("Apply made %v and ended with %v, want nothing made and an error that asks for another run", changes, err)
	}
	for _, reply := range replies {
		if strings.HasPrefix(reply.subject, "$JS.API.STREAM.UPDATE.") {
			t.Fatalf("Apply sent %s with %s, want no update", reply.subject, reply.body)
		}
	}
	return remembering
}

func (h *identityHub) noneOfAnOlderConfiguration(t *testing.T) {
	h.apply(t, h.changed(""))
	before := h.identity(t)
	recovered := map[string]string{
		bus.StreamIDMetadataKey:  "recovered-store",
		"envoy_recovery.before":  before,
		"envoy_recovery.through": "7",
	}
	config := h.info(t).Config
	maps.Copy(config.Metadata, recovered)
	testnats.UpdateStream(t, h.js, config)
	older := func(metadata map[string]any) infoAnswer {
		return func(_ *testing.T, answer map[string]any) {
			held := answer["config"].(map[string]any)
			held["metadata"], held["allow_direct"] = metadata, false
		}
	}
	const most = 59 * time.Second
	for _, row := range []struct {
		name    string
		answers []infoAnswer
	}{
		{"a member that knows no leader holds none", []infoAnswer{inTurn(older(nil), fromNoLeader)}},
		{"a member that knows no leader holds the one before the recovery", []infoAnswer{inTurn(older(map[string]any{bus.StreamIDMetadataKey: before}), fromNoLeader)}},
		{"a leader of 59 seconds holds none", []infoAnswer{inTurn(older(nil), fromLeaderOf(most)), fromLeaderOf(most + time.Second)}},
		{"a leader of 59 seconds holds the one before the recovery", []infoAnswer{inTurn(older(map[string]any{bus.StreamIDMetadataKey: before}), fromLeaderOf(most)), fromLeaderOf(most + time.Second)}},
		{"a member that knows no leader answers after the refused create", []infoAnswer{notFound, inTurn(older(nil), fromNoLeader)}},
		{"a leader of 59 seconds answers after the refused create", []infoAnswer{notFound, inTurn(older(nil), fromLeaderOf(most))}},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn := h.requireAnotherRunAsked(t, h.answering(t, row.answers...))
			if again := h.applyOn(t, conn); len(again) > 0 {
				t.Fatalf("the next Apply changed %v, want nothing", again)
			}
			if held, kept := bus.OwnMetadata(h.info(t).Config.Metadata, 0), h.besideItsStamps(recovered); !maps.Equal(held, kept) {
				t.Fatalf("the store holds the metadata %v, want %v", held, kept)
			}
		})
	}
}

func (h *identityHub) givenUnderASettledLeader(t *testing.T) {
	h.makeWithout(t)
	want := []changeKey{h.changed(identityField)}
	if changed := h.applyOn(t, h.answering(t, fromLeaderOf(time.Minute))); !slices.Equal(changed, want) {
		t.Fatalf("Apply under a leader of 60 seconds changed %v, want %v", changed, want)
	}
	h.identity(t)
}

var unsettledAnswers = []struct {
	name   string
	answer infoAnswer
}{
	{"a member that knows no leader", fromNoLeader},
	{"a leader of 59 seconds", fromLeaderOf(59 * time.Second)},
}

func (h *identityHub) notGivenUnderAnUnsettledLeader(t *testing.T) {
	h.makeWithout(t)
	for _, row := range unsettledAnswers {
		t.Run(row.name, func(t *testing.T) {
			h.requireAnotherRunAsked(t, h.answering(t, row.answer))
			if held := h.info(t).Config.Metadata[bus.StreamIDMetadataKey]; held != "" {
				t.Fatalf("the store holds the identity %s, want none yet", held)
			}
		})
	}
}

func (h *identityHub) staysWhereAnAnswerHoldsNone(t *testing.T) {
	h.makeWithout(t)
	h.apply(t, h.changed(identityField))
	given := h.identity(t)
	for _, row := range unsettledAnswers {
		t.Run(row.name, func(t *testing.T) {
			conn := h.requireAnotherRunAsked(t, h.answering(t, inTurn(holdingNone, row.answer)))
			if again := h.applyOn(t, conn); len(again) > 0 {
				t.Fatalf("the next Apply changed %v, want nothing", again)
			}
			if held := h.identity(t); held != given {
				t.Fatalf("the store holds the identity %s, want the %s that it had", held, given)
			}
		})
	}
}

func (h *identityHub) needsNoSettledLeaderForAnotherSetting(t *testing.T) {
	h.makeWithout(t)
	h.apply(t, h.changed(identityField))
	given := h.identity(t)
	config := h.info(t).Config
	config.MaxBytes /= 2
	testnats.UpdateStream(t, h.js, config)
	want := []changeKey{h.changed("max_bytes")}
	if changed := h.applyOn(t, h.answering(t, fromLeaderOf(10*time.Second))); !slices.Equal(changed, want) {
		t.Fatalf("Apply under a leader of 10 seconds changed %v, want %v", changed, want)
	}
	if held := h.identity(t); held != given {
		t.Fatalf("the store holds the identity %s, want the %s that it had", held, given)
	}
}

func (h *identityHub) needsNoSettledLeader(t *testing.T) {
	h.apply(t, h.changed(""))
	if changed := h.applyOn(t, h.answering(t, fromLeaderOf(10*time.Second))); len(changed) > 0 {
		t.Fatalf("Apply under a leader of 10 seconds changed %v, want nothing", changed)
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestApplysReadAfterARefusedCreateWritesItsLine(t *testing.T) {
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	row := withBucket(rowNamed(t, "KV_"+topology.PrivateProjectsBucket), func(c *nats.KeyValueConfig) { c.Replicas = 1 })
	if _, err := reconcile.Apply(testwait.Context(t), conn, []topology.Store{row}, reconcile.Options{MakeMissing: true}); err != nil {
		t.Fatalf("make the store: %v", err)
	}
	lines := eventlinetest.Install(t, eventline.Listener, "replica-a", time.Hour)
	lagging := &laggingMember{Requester: conn, missing: map[string]string{streamInfoSubject(row): streamNotFound}, always: true}
	changes, err := reconcile.Apply(testwait.Context(t), lagging, []topology.Store{row}, reconcile.Options{MakeMissing: true})
	if err == nil || len(changes) > 0 {
		t.Fatalf("Apply, whose second read found no store, made %v and ended with %v, want nothing made and an error", changes, err)
	}
	want := []eventlinetest.APIError{
		{Family: "STREAM.INFO", Caller: "applyStore", Code: 10059},
		{Family: "STREAM.CREATE", Caller: "makeStream", Code: 10058},
		{Family: "STREAM.INFO", Caller: "makeStore", Code: 10059},
	}
	if got := lines.APIErrors(t); !slices.Equal(got, want) {
		t.Fatalf("Apply wrote the API error lines %+v, want %+v", got, want)
	}
}
