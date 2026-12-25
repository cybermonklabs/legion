//go:build natslive

package markcheck

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// registerOnListener registers session sid on l with consumer delivery under epoch, following
// topics, as a session's client does, and answers the registration's warnings.
func registerOnListener(t *testing.T, l *Listener, sid, epoch string, topics ...string) []string {
	t.Helper()
	body, err := json.Marshal(listenerwire.SubscribeRequest{SessionID: sid, Topics: topics, SelfSubscribed: true,
		Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: epoch}})
	if err != nil {
		t.Fatalf("encode %s's registration: %v", sid, err)
	}
	request, err := http.NewRequest(http.MethodPost, l.URL+"/v1/interests/subscribe", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("make %s's registration: %v", sid, err)
	}
	request.Header.Set("Authorization", "Bearer "+listenerAPIToken)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("register %s on the listener: %v", sid, err)
	}
	defer response.Body.Close()
	var answer struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("the listener answered %s's registration of %v with %s, %v", sid, topics, response.Status, err)
	}
	return answer.Warnings
}

// PutLegacyInterest stores row in the interest bucket as an older listener wrote it, past every
// rule of this build's registry, and answers its revision.
func (r *Rig) PutLegacyInterest(t *testing.T, row store.Interest) uint64 {
	t.Helper()
	ctx := testnats.Context(t)
	kv, err := r.Ops.JetStream("KV_"+bus.InterestBucket).KeyValue(ctx, bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	value, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("encode %s's row: %v", row.SessionID, err)
	}
	revision, err := kv.Put(ctx, row.SessionID, value)
	if err != nil {
		t.Fatalf("store %s's row %s: %v", row.SessionID, value, err)
	}
	return revision
}

// interestTopics are the topics session sid's row in the interest bucket holds.
func (r *Rig) interestTopics(t *testing.T, sid string) []string {
	t.Helper()
	ctx := testnats.Context(t)
	kv, err := r.Ops.JetStream("KV_"+bus.InterestBucket).KeyValue(ctx, bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	entry, err := kv.Get(ctx, sid)
	if err != nil {
		t.Fatalf("read %s's row: %v", sid, err)
	}
	var row store.Interest
	if err := json.Unmarshal(entry.Value(), &row); err != nil {
		t.Fatalf("decode %s's row %s: %v", sid, entry.Value(), err)
	}
	return slices.Sorted(slices.Values(row.Topics))
}

// frameSeq is the stream sequence of the message a relay frame carries.
func frameSeq(t *testing.T, frame listenertest.Frame) uint64 {
	t.Helper()
	seq, err := strconv.ParseUint(frame.Msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
	if err != nil {
		t.Fatalf("a frame carries the stream sequence %q: %v", frame.Msg.Header.Get(bus.RelayHeaderStreamSeq), err)
	}
	return seq
}

// requireOnlyFrame waits for the frame of the message at want on standIn and fails the test where a
// frame of any of withheld comes first.
func requireOnlyFrame(t *testing.T, what string, standIn *listenertest.StandIn, want uint64, withheld ...uint64) {
	t.Helper()
	for until := time.Now().Add(settleWithin); time.Now().Before(until); {
		seq := frameSeq(t, standIn.Next(t))
		switch {
		case seq == want:
			return
		case slices.Contains(withheld, seq):
			t.Fatalf("%s: the session received the frame of the message at %d, want none of %v", what, seq, withheld)
		}
	}
	t.Fatalf("%s: no frame of the message at %d within %v", what, want, settleWithin)
}

// marks-v-owner (12), its first part: three interests stored as an older listener would store them,
// written straight to the interest bucket, one following notifications.envoy.ownerwake.>, one
// following notifications.envoy.mark.owner.> and one a literal mark subject, each in the row of a
// session of its own whose relay runs. Pass: a restart of the rig's listener drops all three, a
// re-registration of each is refused and named in the private warning, no session receives the
// owner wake or the mark source that follow while each receives its own direct message after them,
// and envoy_listener_mark_families_private reads 1 on the listener's /metrics.
func TestMarksVOwner12(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	l := r.StartListener(t, 0, ListenerOptions{})
	ctx := testnats.Context(t)
	forms := []struct{ name, family string }{
		{"ownerwake", native.OwnerWakePrefix + ">"},
		{"mark", native.MarkOwnerPrefix + ">"},
		{"literal", ""},
	}
	standIns := map[string]*listenertest.StandIn{}
	families := map[string]string{}
	for _, form := range forms {
		sid := "ses_family_" + form.name
		family := form.family
		if family == "" {
			literal, err := native.MarkSubject(nativeaccounts.RigOwner, sid)
			if err != nil {
				t.Fatalf("the mark subject of %s: %v", sid, err)
			}
			family = literal
		}
		families[sid] = family
		standIns[sid] = listenertest.StartStandIn(t, r.Rig.ConnectSession(t, 0, sid), sid, listenertest.Done)
		own := contracts.AgentSubject(Project, sid)
		if warnings := registerOnListener(t, l, sid, "epoch-1", own); len(warnings) != 0 {
			t.Fatalf("%s's registration of its own subject warns %q, want none", sid, warnings)
		}
		seq, err := r.Senders.Daemon(ctx, sid, []byte(fmt.Sprintf(`{"test":"before the legacy row of %s"}`, sid)))
		if err != nil {
			t.Fatalf("store a message to %s: %v", sid, err)
		}
		requireOnlyFrame(t, sid+"'s relay before the legacy row", standIns[sid], seq)
		r.PutLegacyInterest(t, store.Interest{SessionID: sid, MachineID: fanouttest.RigListener.MachineID, Topics: []string{own, family}, UpdatedAt: time.Now().UnixMilli()})
	}

	l.Restart(t)
	awaitSeries(t, l, markFamiliesPrivate, 1)
	for sid := range families {
		if topics := r.interestTopics(t, sid); !slices.Equal(topics, []string{contracts.AgentSubject(Project, sid)}) {
			t.Errorf("after the restart %s's row holds %v, want its own subject alone", sid, topics)
		}
	}
	for sid, family := range families {
		warnings := registerOnListener(t, l, sid, "epoch-1", contracts.AgentSubject(Project, sid), family)
		if !slices.ContainsFunc(warnings, func(w string) bool {
			return strings.HasPrefix(w, family+" was not registered: it reaches a private stream subject")
		}) {
			t.Errorf("%s's re-registration of %s warns %q, want it named under the private rule", sid, family, warnings)
		}
		if topics := r.interestTopics(t, sid); slices.Contains(topics, family) {
			t.Errorf("after its re-registration %s's row holds %v, want no %s", sid, topics, family)
		}
	}

	wake, err := r.Ops.JetStream(bus.Stream).Publish(ctx, native.OwnerWakePrefix+nativeaccounts.RigOwner, []byte(`{"test":"an owner wake"}`))
	if err != nil {
		t.Fatalf("store an owner wake: %v", err)
	}
	for sid := range families {
		_, mark := r.Mark(t, sid, 1, 1)
		seq, err := r.Senders.Daemon(ctx, sid, []byte(fmt.Sprintf(`{"test":"after the mark of %s"}`, sid)))
		if err != nil {
			t.Fatalf("store a message to %s: %v", sid, err)
		}
		requireOnlyFrame(t, sid+"'s relay after the restart", standIns[sid], seq, wake.Sequence, mark)
	}
	awaitSeries(t, l, markFamiliesPrivate, 1)

	// After that cleanup, an older listener's same-epoch registration of a running relay's session
	// widens its row and its consumer's filter to both families with no registration through this
	// listener, first with its session write and then with that write refused.
	const old = "ses_family_mark"
	own := contracts.AgentSubject(Project, old)
	for _, sessionWrite := range []bool{true, false} {
		what := fmt.Sprintf("an older listener's registration of %s, its session write landing %t", old, sessionWrite)
		r.OldRegistration(t, old, sessionWrite)
		written := r.sessionRowRevision(t, old)
		awaitSeries(t, l, markFamiliesPrivate, 0)
		within(t, what+": the cleanup of its row and filter", settleWithin, func() (string, bool) {
			topics, filters := r.interestTopics(t, old), r.consumerFilters(t, old)
			return fmt.Sprintf("row %v, filter %v", topics, filters), slices.Equal(topics, []string{own}) && !slices.ContainsFunc(filters, namesAMarkFamily)
		})
		if revision := r.sessionRowRevision(t, old); revision != written {
			t.Errorf("%s: the session row moved from revision %d to %d during the cleanup, want no session-row write", what, written, revision)
		}
		awaitSeries(t, l, markFamiliesPrivate, 1)
	}
}

// markFamilies are the two private mark families an older listener's registration follows.
var markFamilies = []string{native.OwnerWakePrefix + ">", native.MarkOwnerPrefix + ">"}

// namesAMarkFamily reports whether subject overlaps a mark family.
func namesAMarkFamily(subject string) bool {
	return slices.ContainsFunc(markFamilies, func(family string) bool { return bus.SubjectsOverlap(subject, family) })
}

// consumerFilters are the filters of session sid's consumer, sorted.
func (r *Rig) consumerFilters(t *testing.T, sid string) []string {
	t.Helper()
	name, ok := bus.SessionConsumerName(sid)
	if !ok {
		t.Fatalf("no consumer is named after %s", sid)
	}
	consumer, err := r.Ops.JetStream(bus.Stream).Consumer(testnats.Context(t), bus.Stream, name)
	if err != nil {
		t.Fatalf("read %s's consumer: %v", sid, err)
	}
	config := consumer.CachedInfo().Config
	filters := slices.Clone(config.FilterSubjects)
	if config.FilterSubject != "" {
		filters = append(filters, config.FilterSubject)
	}
	slices.Sort(filters)
	return filters
}

// sessionRowRevision is the revision of session sid's row in the session registry.
func (r *Rig) sessionRowRevision(t *testing.T, sid string) uint64 {
	t.Helper()
	ctx := testnats.Context(t)
	kv, err := r.Ops.JetStream("KV_"+bus.SessionBucket).KeyValue(ctx, bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	entry, err := kv.Get(ctx, sid)
	if err != nil {
		t.Fatalf("read %s's session row: %v", sid, err)
	}
	return entry.Revision()
}

// OldRegistration writes what an older listener's same-epoch registration of session sid writes:
// its consumer's filter and its interest row, each with both mark families, and then, with
// sessionWrite, its session row again as it stands.
func (r *Rig) OldRegistration(t *testing.T, sid string, sessionWrite bool) {
	t.Helper()
	ctx := testnats.Context(t)
	name, ok := bus.SessionConsumerName(sid)
	if !ok {
		t.Fatalf("no consumer is named after %s", sid)
	}
	js := r.Ops.JetStream(bus.Stream)
	consumer, err := js.Consumer(ctx, bus.Stream, name)
	if err != nil {
		t.Fatalf("read %s's consumer: %v", sid, err)
	}
	config := consumer.CachedInfo().Config
	config.FilterSubjects = append(r.consumerFilters(t, sid), markFamilies...)
	config.FilterSubject = ""
	if _, err := js.UpdateConsumer(ctx, bus.Stream, config); err != nil {
		t.Fatalf("widen %s's consumer filter to both mark families: %v", sid, err)
	}
	r.PutLegacyInterest(t, store.Interest{SessionID: sid, MachineID: fanouttest.RigListener.MachineID,
		Topics: append([]string{contracts.AgentSubject(Project, sid)}, markFamilies...), UpdatedAt: time.Now().UnixMilli()})
	if !sessionWrite {
		return
	}
	kv, err := r.Ops.JetStream("KV_"+bus.SessionBucket).KeyValue(ctx, bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	entry, err := kv.Get(ctx, sid)
	if err != nil {
		t.Fatalf("read %s's session row: %v", sid, err)
	}
	if _, err := kv.Put(ctx, sid, entry.Value()); err != nil {
		t.Fatalf("write %s's session row again as an older listener's registration does: %v", sid, err)
	}
}
