package envoyload

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/replyholdrelay"
	"github.com/sjawhar/envoy/internal/store"
)

func storedAtFence(ctx context.Context, v driverReads, fence uint64) ([]StoredMessage, error) {
	stored, err := v.StoredThrough(ctx, fence)
	if err != nil {
		return nil, err
	}
	end, _ := slices.BinarySearchFunc(stored, fence, func(m StoredMessage, seq uint64) int { return cmp.Compare(m.StreamSeq, seq) })
	if end < len(stored) && stored[end].StreamSeq == fence {
		end++
	}
	return nonNilSlice(stored[:end:end]), nil
}

func (a *countersAttempt) readStored(ctx context.Context, v driverReads, fence uint64) {
	stored, err := storedAtFence(ctx, v, fence)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.stored, a.storedErr = stored, ""
	if err != nil {
		a.storedErr = err.Error()
	}
}

func (a *countersAttempt) buildInput(out *runRecord, fin *FinalizationInput) {
	b := &OwedAgeBuild{Commit: a.listenerCommit(), ServedSeriesError: "the finalization gives no listener BuildResult"}
	if fin != nil {
		for _, built := range fin.Builds {
			if built.Program != programListener {
				continue
			}
			if built.Commit != nil {
				b.Commit = *built.Commit
			}
			switch {
			case built.Error != nil:
				b.ServedSeriesError = *built.Error
			case built.ServedSeries == nil:
				b.ServedSeriesError = "the listener BuildResult holds no served-series file at its build identity"
			default:
				b.ServedSeries, b.ServedSeriesError = []byte(strings.Join(built.ServedSeries, "\n")), ""
			}
			break
		}
	}
	out.ListenerBuild = b
	if b.ServedSeries != nil || beforeCounters(a.run) {
		delete(out.absent, inputServed)
	} else {
		out.absent[inputServed] = b.ServedSeriesError
	}
}

func ledgerCountsOf(ledger DriverLedger) ([]countersLedgerCount, error) {
	type key struct{ instance, series, plugin, version string }
	type delta struct {
		at    time.Time
		count float64
	}
	changes := map[key][]delta{}
	sessions := map[string]LedgerSession{}
	add := func(k key, from time.Time, to *time.Time) error {
		if k.instance == "" || from.IsZero() || to != nil && to.Before(from) {
			return fmt.Errorf("invalid ledger span at %s for %s", from, k.instance)
		}
		if to != nil && to.Equal(from) {
			return nil
		}
		changes[k] = append(changes[k], delta{from, 1})
		if to != nil {
			changes[k] = append(changes[k], delta{*to, -1})
		}
		return nil
	}
	for _, session := range ledger.Sessions {
		sessions[session.SessionID] = session
		for _, span := range session.Listeners {
			if err := add(key{span.Instance, liveSessionsSeries, session.Plugin, session.PluginVersion}, span.From, span.To); err != nil {
				return nil, err
			}
		}
	}
	for _, role := range ledger.Roles {
		session, ok := sessions[role.SessionID]
		if !ok {
			return nil, fmt.Errorf("role %s names session %s absent from the ledger", role.Role, role.SessionID)
		}
		for _, span := range session.Listeners {
			from, to := span.From, span.To
			if role.From.After(from) {
				from = role.From
			}
			if role.To != nil && (to == nil || role.To.Before(*to)) {
				to = role.To
			}
			if to != nil && !to.After(from) {
				continue
			}
			if err := add(key{instance: span.Instance, series: rolesHeldSeries}, from, to); err != nil {
				return nil, err
			}
		}
	}
	keys := slices.Collect(maps.Keys(changes))
	slices.SortFunc(keys, func(a, b key) int {
		return cmp.Or(strings.Compare(a.instance, b.instance), strings.Compare(a.series, b.series), strings.Compare(a.plugin, b.plugin), strings.Compare(a.version, b.version))
	})
	var out []countersLedgerCount
	for _, k := range keys {
		list := changes[k]
		slices.SortFunc(list, func(a, b delta) int { return a.at.Compare(b.at) })
		count := 0.0
		for i := 0; i < len(list); {
			at := list[i].at
			for i < len(list) && list[i].at.Equal(at) {
				count += list[i].count
				i++
			}
			labels := map[string]string{}
			if k.series == liveSessionsSeries {
				labels = map[string]string{"plugin": k.plugin, "plugin_version": k.version}
			}
			out = append(out, countersLedgerCount{InstanceID: k.instance, At: at, Series: k.series, Labels: labels, Count: count})
		}
	}
	return nonNilSlice(out), nil
}

func ledgerStateInputs(ledger DriverLedger, registrations []RegistrationTranscript, stops []StopTranscript) ([]RegistrationTranscript, []StopTranscript) {
	for _, session := range ledger.Sessions {
		for i, span := range session.Listeners {
			registrations = append(registrations, RegistrationTranscript{SessionID: session.SessionID, ListenerInstance: span.Instance, At: span.From, Status: http.StatusOK})
			if span.To != nil && (i+1 == len(session.Listeners) || !session.Listeners[i+1].From.Equal(*span.To)) {
				stops = append(stops, StopTranscript{SessionID: session.SessionID, StartedAt: *span.To, Delete: StopAnswer{Status: http.StatusOK, AnsweredAt: *span.To}})
			}
		}
	}
	return registrations, stops
}

func connectionGapsOf(rec DriverRecord, stops []StopTranscript, registrations []RegistrationTranscript) []OwedGap {
	bySession := map[string][]RegistrationTranscript{}
	for _, r := range registrations {
		if r.Status == http.StatusOK {
			bySession[r.SessionID] = append(bySession[r.SessionID], r)
		}
	}
	for id := range bySession {
		slices.SortFunc(bySession[id], func(a, b RegistrationTranscript) int { return a.At.Compare(b.At) })
	}
	start := func(id string, at time.Time) time.Time {
		for _, r := range bySession[id] {
			if !r.At.After(at) {
				return r.At
			}
		}
		for _, s := range rec.Ledger.Sessions {
			if s.SessionID == id && len(s.Listeners) > 0 {
				return s.Listeners[0].From
			}
		}
		return time.Time{}
	}
	nextRegistration := func(id string, from time.Time) time.Time {
		for _, r := range bySession[id] {
			if r.At.After(from) {
				return r.At
			}
		}
		return rec.At
	}
	gaps := slices.Clone(rec.ConnectionGaps)
	slices.SortStableFunc(gaps, func(a, b ConnectionGap) int { return a.At.Compare(b.At) })
	var out []OwedGap
	for i, g := range gaps {
		from, to := g.At, nextRegistration(g.SessionID, g.At)
		cause := fmt.Sprintf("%s on %s: %s", g.Kind, g.Subject, g.Error)
		switch g.Kind {
		case GapDisconnect:
			intentional := false
			if g.Error == "" {
				for _, s := range stops {
					closed := cmp.Or(s.Delete.AnsweredAt, s.StartedAt)
					if s.SessionID == g.SessionID && !g.At.Before(closed) && !g.At.After(nextRegistration(g.SessionID, closed)) {
						intentional = true
						break
					}
				}
			}
			if intentional {
				continue
			}
			for _, next := range gaps[i+1:] {
				if next.SessionID == g.SessionID && next.Kind == GapReconnect {
					to = next.At
					break
				}
			}
		case GapSlowConsumer, GapReconnect:
			from = start(g.SessionID, g.At)
			if g.Kind == GapReconnect {
				to = g.At
				for j := i - 1; j >= 0; j-- {
					if gaps[j].SessionID == g.SessionID && gaps[j].Kind == GapDisconnect {
						from = gaps[j].At
						break
					}
				}
			}
		}
		out = append(out, OwedGap{Session: g.SessionID, From: from, To: to, Cause: cause, ConnectionLoss: true})
	}
	for _, d := range rec.SubscriptionDrops {
		if d.Dropped <= 0 {
			continue
		}
		out = append(out, OwedGap{Session: d.SessionID, From: start(d.SessionID, rec.At), To: rec.At, Cause: fmt.Sprintf("subscription %s dropped %d frames; the record gives no individual drop time", d.Subject, d.Dropped), ConnectionLoss: true})
	}
	return out
}

func (a *countersAttempt) listenerLog(ctx context.Context, v driverReads, instance string) (ListenerLog, error) {
	var spool *ProcessSpool
	for _, g := range v.Generations() {
		if g.Program == programListener && g.InstanceID == instance {
			spool = g.Spool
			break
		}
	}
	if spool == nil {
		return ListenerLog{}, fmt.Errorf("listener %s has no DriverGeneration.Spool", instance)
	}
	reader, ok := a.store.(ObjectReader)
	if !ok {
		return ListenerLog{}, errors.New("the attempt's store cannot read listener output")
	}
	a.mu.Lock()
	if a.listenerLogs == nil {
		a.listenerLogs = map[string]*listenerLogFollow{}
	}
	follow := a.listenerLogs[instance]
	if follow == nil {
		follow = newListenerLogFollow()
		a.listenerLogs[instance] = follow
	}
	a.mu.Unlock()
	return follow.read(ctx, spool, reader, instance)
}

func (a *countersAttempt) listenerControls(v driverReads) *listenerControls {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.controls == nil {
		a.controls = &listenerControls{log: func(ctx context.Context, instance string) (ListenerLog, error) {
			return a.listenerLog(ctx, v, instance)
		}}
	}
	return a.controls
}

func (a *countersAttempt) interposeListenerNATS(ctx context.Context, g DriverGeneration, target string) (string, error) {
	relay, err := replyholdrelay.Start(ctx, "127.0.0.1:0", target, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+bus.ListenerDurable(g.MachineID))
	if err != nil {
		return "", err
	}
	relay.SetHolding(false)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.bindingRelays == nil {
		a.bindingRelays = map[string]*replyholdrelay.Relay{}
	}
	if _, exists := a.bindingRelays[g.InstanceID]; exists {
		_ = relay.Close()
		return "", fmt.Errorf("listener %s already has a binding reply relay", g.InstanceID)
	}
	a.bindingRelays[g.InstanceID] = relay
	return relay.URL(), nil
}

func (a *countersAttempt) holdBindingReplies(_ context.Context, instance string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	relay := a.bindingRelays[instance]
	if relay == nil {
		return fmt.Errorf("listener %s has no prepared binding reply relay", instance)
	}
	relay.SetHolding(true)
	return nil
}

func (a *countersAttempt) bindingRepliesHeld(instance string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	relay := a.bindingRelays[instance]
	return relay != nil && relay.Held()
}

type harnessCensusStream struct{ ObserverCensusStream }

var _ CensusCaseStream = harnessCensusStream{}

func (s harnessCensusStream) Publish(ctx context.Context, subject string, payload []byte) (uint64, error) {
	js, err := s.Conn.JetStream()
	if err != nil {
		return 0, err
	}
	ack, err := js.Publish(subject, payload, nats.Context(ctx))
	if err != nil {
		return 0, err
	}
	return ack.Sequence, nil
}
func (s harnessCensusStream) DeleteMessage(ctx context.Context, seq uint64) error {
	js, err := s.Conn.JetStream()
	if err != nil {
		return err
	}
	return js.DeleteMsg(bus.Stream, seq, nats.Context(ctx))
}
func (s harnessCensusStream) PurgeBelow(ctx context.Context, seq uint64) error {
	js, err := s.Conn.JetStream()
	if err != nil {
		return err
	}
	return js.PurgeStream(bus.Stream, &nats.StreamPurgeRequest{Sequence: seq}, nats.Context(ctx))
}
func (s harnessCensusStream) HasMessage(ctx context.Context, seq uint64) (bool, []byte, error) {
	body, err := json.Marshal(map[string]uint64{"seq": seq})
	if err != nil {
		return false, nil, err
	}
	msg, err := s.Conn.RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+bus.Stream, body)
	if err != nil {
		return false, nil, err
	}
	var answer struct {
		Error   *nats.APIError  `json:"error"`
		Message json.RawMessage `json:"message"`
	}
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		return false, msg.Data, err
	}
	if answer.Error != nil {
		if answer.Error.ErrorCode == 10037 {
			return false, msg.Data, nil
		}
		return false, msg.Data, answer.Error
	}
	if !presentJSON(answer.Message) {
		return false, msg.Data, errors.New("STREAM.MSG.GET answered with neither a message nor a native no-message error")
	}
	return true, msg.Data, nil
}
func (s harnessCensusStream) DeleteCensusBucket(ctx context.Context) error {
	js, err := jetstream.New(s.Conn)
	if err != nil {
		return err
	}
	return js.DeleteKeyValue(ctx, bus.CensusBucket)
}
func (s harnessCensusStream) DeleteCensusConsumer(ctx context.Context) error {
	js, err := jetstream.New(s.Conn)
	if err != nil {
		return err
	}
	return js.DeleteConsumer(ctx, bus.Stream, bus.CensusDurable)
}
func (s harnessCensusStream) InterestRow(ctx context.Context, session string) (store.Interest, bool, error) {
	js, err := jetstream.New(s.Conn)
	if err != nil {
		return store.Interest{}, false, err
	}
	kv, err := js.KeyValue(ctx, bus.InterestBucket)
	if err != nil {
		return store.Interest{}, false, err
	}
	entry, err := kv.Get(ctx, session)
	if errors.Is(err, jetstream.ErrKeyNotFound) || errors.Is(err, jetstream.ErrKeyDeleted) {
		return store.Interest{}, false, nil
	}
	if err != nil {
		return store.Interest{}, false, err
	}
	var row store.Interest
	if err := json.Unmarshal(entry.Value(), &row); err != nil {
		return row, false, err
	}
	return row, true, nil
}
func (s harnessCensusStream) PutInterestRow(ctx context.Context, row store.Interest) ([]byte, error) {
	data, err := json.Marshal(row)
	if err != nil {
		return nil, err
	}
	js, err := jetstream.New(s.Conn)
	if err != nil {
		return nil, err
	}
	kv, err := js.KeyValue(ctx, bus.InterestBucket)
	if err != nil {
		return nil, err
	}
	_, err = kv.Put(ctx, row.SessionID, data)
	return data, err
}
func (s harnessCensusStream) PrivateStream(ctx context.Context) (PrivateStreamConfig, error) {
	js, err := s.Conn.JetStream()
	if err != nil {
		return PrivateStreamConfig{}, err
	}
	info, err := js.StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		return PrivateStreamConfig{}, err
	}
	return PrivateStreamConfig{Name: info.Config.Name, Subjects: info.Config.Subjects, Retention: info.Config.Retention.String(), Storage: info.Config.Storage.String()}, nil
}
func (s harnessCensusStream) AddPrivateSubject(ctx context.Context, subject string) error {
	js, err := s.Conn.JetStream()
	if err != nil {
		return err
	}
	info, err := js.StreamInfo(bus.Stream, nats.Context(ctx))
	if err != nil {
		return err
	}
	if !slices.Contains(info.Config.Subjects, subject) {
		info.Config.Subjects = append(info.Config.Subjects, subject)
	}
	_, err = js.UpdateStream(&info.Config, nats.Context(ctx))
	return err
}

func (a *countersAttempt) closeInputs() {
	a.mu.Lock()
	relays, controls := a.bindingRelays, a.controls
	a.bindingRelays, a.controls = nil, nil
	a.mu.Unlock()
	for _, relay := range relays {
		_ = relay.Close()
	}
	if controls != nil {
		controls.close()
	}
}

func (a *countersAttempt) captureBindings(ctx context.Context, v driverReads) []string {
	var processes []BindingGaugeProcess
	var problems []string
	controls := a.listenerControls(v)
	for _, g := range v.Generations() {
		if g.Program != programListener || g.Edge {
			continue
		}
		log, err := a.listenerLog(ctx, v, g.InstanceID)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		p := BindingGaugeProcess{InstanceID: g.InstanceID, MachineID: g.MachineID}
		for _, r := range log.Records {
			if r.Event == relayEventBind {
				p.Generation, p.SubscriptionSubject = r.BindID, r.DeliverSubject
			}
		}
		events, err := controls.Events(ctx, g.InstanceID, 0)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		var last *listenertest.Event
		for i := range events {
			e := &events[i]
			if e.Kind == listenertest.EventBindingReadSettled && e.Binding != nil &&
				e.Binding.Result == listenertest.BindingReadPositive && e.Binding.Generation == p.Generation &&
				e.Binding.Subject == p.SubscriptionSubject && (last == nil || e.Binding.Started.After(last.Binding.Started)) {
				last = e
			}
		}
		if last != nil {
			data, err := json.Marshal(last)
			if err != nil {
				problems = append(problems, err.Error())
				continue
			}
			ref, err := a.storeObject(ctx, fmt.Sprintf("binding-observations/%s/%d.json", g.InstanceID, last.Seq), data)
			if err != nil {
				problems = append(problems, err.Error())
				continue
			}
			p.PositiveEvidence = []BindingGaugeEvidence{{Kind: "consumer_info_read", ReadStartedAt: last.Binding.Started,
				Generation: p.Generation, Subject: p.SubscriptionSubject, Report: &ref}}
		}
		metric, err := controls.MetricClock(ctx, g.InstanceID)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		p.MetricClock = []BindingGaugeClockMove{{HostAt: a.clock.Now(), MetricClockAt: metric.Now}}
		processes = append(processes, p)
	}
	a.mu.Lock()
	a.bindingProcesses = processes
	a.mu.Unlock()
	return problems
}

func liveLedgerCount(record runRecord, machines map[string]string, instance, series string, labels map[string]string, at time.Time) (float64, string) {
	states := newOwedStateBook(record.States)
	live := map[string]bool{}
	var count float64
	for _, session := range record.SessionLedger.Sessions {
		belongs := slices.ContainsFunc(session.Listeners, func(span LedgerSpan) bool {
			return !at.Before(span.From) && (span.To == nil || at.Before(*span.To)) && machines[span.Instance] == machines[instance]
		})
		if !belongs {
			continue
		}
		state, known := states.at(session.SessionID, at)
		if !known {
			return 0, session.SessionID + "'s registry state is unknown"
		}
		if state != registryLive {
			continue
		}
		live[session.SessionID] = true
		if series == liveSessionsSeries && labels["plugin"] == session.Plugin && labels["plugin_version"] == session.PluginVersion {
			count++
		}
	}
	if series == rolesHeldSeries {
		for _, role := range record.SessionLedger.Roles {
			if live[role.SessionID] && !at.Before(role.From) && (role.To == nil || at.Before(*role.To)) {
				count++
			}
		}
	}
	return count, ""
}

func bindingInputsRequired(run RunFile) bool {
	for _, check := range run.Checks {
		manifest, ok := CheckClauseManifest(check)
		if !ok {
			continue
		}
		required, err := manifest.RequiredClauses(run.Variant)
		if err != nil {
			continue
		}
		for _, clause := range required {
			if strings.HasSuffix(clause, ".series") || clause == "traffic.live-sessions" || clause == "traffic.roles" ||
				clause == "hb-production.counters-complete" || clause == "hb-production.counters-tolerance" {
				return true
			}
		}
	}
	return false
}
