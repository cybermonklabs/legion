//go:build natslive

package markcheck

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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

// A private delivery cannot become a pause probe: publishFrame rejects it before recording an
// unanswered frame. The probe guard is exercised by the listener's injected-frame test instead.
func TestMarksVOwner12(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	l := r.StartListener(t, 0, ListenerOptions{Proxy: true})
	l.options.Binary = listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}})
	l.options.Observe = true
	l.options.Env = append(l.options.Env, "ENVOY_RELAY_LOG=1")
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
	ownerAwaitSeries(t, l, markFamiliesPrivate, 1)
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
	ownerAwaitSeries(t, l, markFamiliesPrivate, 1)

	const old = "ses_family_mark"
	own := contracts.AgentSubject(Project, old)
	for _, sessionWrite := range []bool{true, false} {
		what := fmt.Sprintf("an older listener's registration of %s, its session write landing %t", old, sessionWrite)
		r.OldRegistration(t, old, sessionWrite)
		written := r.sessionRowRevision(t, old)
		ownerAwaitSeries(t, l, markFamiliesPrivate, 0)
		within(t, what+": the cleanup of its row and filter", settleWithin, func() (string, bool) {
			topics, filters := r.interestTopics(t, old), r.consumerFilters(t, old)
			return fmt.Sprintf("row %v, filter %v", topics, filters), slices.Equal(topics, []string{own}) && !slices.ContainsFunc(filters, namesAMarkFamily)
		})
		if revision := r.sessionRowRevision(t, old); revision != written {
			t.Errorf("%s: the session row moved from revision %d to %d during the cleanup, want no session-row write", what, written, revision)
		}
		ownerAwaitSeries(t, l, markFamiliesPrivate, 1)
	}

	const stoppedSession, stoppedPublic = "ses_family_stopped", "notifications.team.mark-family-stopped"
	stoppedAt := time.Now().Add(-time.Hour).UnixMilli()
	r.PutLegacyInterest(t, store.Interest{SessionID: stoppedSession, Stopped: true, UpdatedAt: stoppedAt,
		Topics: []string{stoppedPublic, native.OwnerWakePrefix + ">"}})
	l.Restart(t)
	ownerAwaitSeries(t, l, markFamiliesPrivate, 1)
	stopped := r.legacyInterest(t, stoppedSession)
	if !stopped.Stopped || stopped.UpdatedAt != stoppedAt || !slices.Equal(stopped.Topics, []string{stoppedPublic}) {
		t.Fatalf("the cleanup changed the stopped row to %+v, want it stopped at %d with its public topic %s", stopped, stoppedAt, stoppedPublic)
	}

	name, _ := bus.SessionConsumerName(old)
	update := "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + name
	refused := l.Proxy.RefuseRequests(update, "")
	t.Cleanup(refused.Release)
	r.OldRegistration(t, old, false)
	written := r.sessionRowRevision(t, old)
	within(t, "the cleanup to clean the row while its consumer repair is refused", settleWithin, func() (string, bool) {
		topics := r.interestTopics(t, old)
		return fmt.Sprintf("topics %v, repairs refused %d", topics, refused.Requests()),
			slices.Equal(topics, []string{own}) && refused.Requests() > 0
	})
	within(t, "the failed filter repair to return to the cleanup", settleWithin, func() (string, bool) {
		lines := l.Output.Lines("listener could not confirm a session consumer's filter free of the private mark families")
		return lines, lines != ""
	})
	ownerAwaitSeries(t, l, markFamiliesPrivate, 0)
	refused.Release()
	within(t, "the owed repair to finish after its row was cleaned, without another session write", settleWithin, func() ([]string, bool) {
		filters := r.consumerFilters(t, old)
		return filters, !slices.ContainsFunc(filters, namesAMarkFamily)
	})
	ownerAwaitSeries(t, l, markFamiliesPrivate, 1)
	if revision := r.sessionRowRevision(t, old); revision != written {
		t.Fatalf("the owed repair moved the session row from %d to %d without a heartbeat", written, revision)
	}

	l.Terminate(t)
	l.WaitExit(t, "the consumer-granted listener to stop before the observation-only listener starts")
	r.OldRegistration(t, old, false)
	kv, err := r.Ops.JetStream("KV_"+bus.InterestBucket).KeyValue(ctx, bus.InterestBucket)
	if err != nil {
		t.Fatal(err)
	}
	dirty, err := kv.Get(ctx, old)
	if err != nil {
		t.Fatal(err)
	}
	observer := r.StartListener(t, 1, ListenerOptions{NoConsumerGrant: true, Proxy: true})
	consumerCalls := observer.Proxy.RecordPublishes("$JS.API.CONSUMER.")
	observer.Restart(t)
	ownerAwaitSeries(t, observer, markFamiliesPrivate, 0)
	observeUntil := time.Now().Add(35 * time.Second)
	within(t, "the Dispatch-grant listener to complete a grant probe over the dirty row", settleWithin, func() (int, bool) {
		calls := consumerCalls.Publishes()
		var sawList bool
		for _, call := range calls {
			if strings.HasPrefix(call.Subject, "$JS.API.CONSUMER.LIST.") {
				sawList = true
				continue
			}
			if strings.Contains(call.Subject, bus.Stream+"."+name) {
				t.Fatalf("the Dispatch-grant listener attempted a consumer repair: %s", call.Subject)
			}
		}
		return len(calls), sawList && time.Now().After(observeUntil)
	})
	if row, err := kv.Get(ctx, old); err != nil || row.Revision() != dirty.Revision() {
		t.Fatalf("the Dispatch-grant listener rewrote the dirty row: %v, want revision %d", err, dirty.Revision())
	}
	if filters := r.consumerFilters(t, old); !slices.ContainsFunc(filters, namesAMarkFamily) {
		t.Fatalf("the Dispatch-grant listener repaired the dirty consumer: %v", filters)
	}
	l.start(t)
	ownerAwaitSeries(t, l, markFamiliesPrivate, 1)
	ownerAwaitSeries(t, observer, markFamiliesPrivate, 1)

	l.Proxy.Cut()
	within(t, "the listener's interest watch to become unhealthy while its connection is cut", 4*time.Minute, func() (string, bool) {
		value := ownerListenerSeries(t, l, markFamiliesPrivate)
		return fmt.Sprint(value), value == 0
	})
	r.PutLegacyInterest(t, store.Interest{SessionID: old, MachineID: fanouttest.RigListener.MachineID,
		Topics: append([]string{own}, markFamilies...), UpdatedAt: time.Now().UnixMilli()})
	l.Proxy.Restore()
	ownerAwaitSeries(t, l, markFamiliesPrivate, 1)
	if topics := r.interestTopics(t, old); !slices.Equal(topics, []string{own}) {
		t.Fatalf("after the watch recovered the row still follows private subjects: %v", topics)
	}
	if filters := r.consumerFilters(t, old); slices.ContainsFunc(filters, namesAMarkFamily) {
		t.Fatalf("after the watch recovered its local repair is unfinished: %v", filters)
	}
	ownerPrivateDeliveries(t, r, l)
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
	kv, err := r.Ops.JetStream("KV_"+bus.SessionBucket).KeyValue(ctx, bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	entry, err := kv.Get(ctx, sid)
	if err != nil {
		t.Fatalf("read %s's session row: %v", sid, err)
	}
	if !sessionWrite {
		if _, err := kv.Update(ctx, sid, entry.Value(), entry.Revision()+1); err == nil {
			t.Fatal("the older listener's stale session write was accepted")
		}
		return
	}
	if _, err := kv.Put(ctx, sid, entry.Value()); err != nil {
		t.Fatalf("write %s's session row again as an older listener's registration does: %v", sid, err)
	}
}

func (r *Rig) legacyInterest(t *testing.T, sid string) store.Interest {
	t.Helper()
	kv, err := r.Ops.JetStream("KV_"+bus.InterestBucket).KeyValue(testnats.Context(t), bus.InterestBucket)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := kv.Get(testnats.Context(t), sid)
	if err != nil {
		t.Fatal(err)
	}
	var row store.Interest
	if err := json.Unmarshal(entry.Value(), &row); err != nil {
		t.Fatal(err)
	}
	return row
}

func ownerListenerSeries(t *testing.T, l *Listener, name string) float64 {
	t.Helper()
	response, err := http.Get(l.MetricsURL())
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("read %s: %s, %v", l.MetricsURL(), response.Status, err)
	}
	for line := range strings.Lines(string(body)) {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == name {
			value, err := strconv.ParseFloat(fields[1], 64)
			if err != nil {
				t.Fatal(err)
			}
			return value
		}
	}
	t.Fatalf("%s has no sample of %s", l.MetricsURL(), name)
	return 0
}

func ownerAwaitSeries(t *testing.T, l *Listener, name string, want float64) {
	t.Helper()
	within(t, name+" to read "+strconv.FormatFloat(want, 'g', -1, 64), settleWithin, func() (float64, bool) {
		value := ownerListenerSeries(t, l, name)
		return value, value == want
	})
}
