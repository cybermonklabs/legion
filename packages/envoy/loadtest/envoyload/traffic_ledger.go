package envoyload

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// TrafficLedgerInput is what TrafficLedgerValues reads: the session driver's whole-run ledger, the
// run's events, the settled cut's scrape of every program (CountersEvidence.Final) and every
// listener generation the run lists.
type TrafficLedgerInput struct {
	Ledger    DriverLedger
	Events    []EventRecord
	Cut       []ProgramMetrics
	Listeners []string
}

// TrafficLedgerValues is the harness's value of envoy_registrations_total,
// envoy_session_starts_total and envoy_session_ends_total from the driver's own record. CompareSeries
// compares cumulative values and reads the baseline only for exercise, so activity before the
// baseline counts. Each act counts where it ended before its listener's read in the settled cut;
// one the record cannot place or decide leaves its value with no value and names why.
func TrafficLedgerValues(in TrafficLedgerInput) ([]HarnessValue, []string) {
	type count struct {
		value   float64
		reasons []string
	}
	type window struct{ from, to time.Time }
	type moment struct {
		session      string
		at           time.Time
		registration *RegistrationTranscript
		stop         *StopTranscript
		reap         *reapedSession
		unreaped     *reapedSession
	}
	type state struct {
		present        bool
		stopReason     string
		writeReason    string
		writeFrom      time.Time
		writeInstances []string
	}
	windows := map[string]window{}
	var first, last time.Time
	var problems []string
	var scrape, registrations, starts, clean, reaped count
	pairReasons := map[[2]string][]string{}
	counts := map[[2]string]map[string]float64{}
	problem := func(reason string, into ...*count) {
		if !slices.Contains(problems, reason) {
			problems = append(problems, reason)
		}
		for _, c := range into {
			if !slices.Contains(c.reasons, reason) {
				c.reasons = append(c.reasons, reason)
			}
		}
	}
	pairProblem := func(pair [2]string, reason string) {
		if counts[pair] == nil {
			counts[pair] = map[string]float64{}
		}
		problem(reason)
		if !slices.Contains(pairReasons[pair], reason) {
			pairReasons[pair] = append(pairReasons[pair], reason)
		}
	}

	for _, m := range in.Cut {
		if m.Program != programListener {
			continue
		}
		if _, duplicate := windows[m.InstanceID]; duplicate || m.Error != "" || m.InstanceID == "" || m.StartedAt.IsZero() || m.CompletedAt.Before(m.StartedAt) {
			problem(fmt.Sprintf("listener generation %q has no single complete read in the settled cut", m.InstanceID), &scrape, &registrations, &starts, &clean, &reaped)
			continue
		}
		windows[m.InstanceID] = window{m.StartedAt, m.CompletedAt}
		if first.IsZero() || m.StartedAt.Before(first) {
			first = m.StartedAt
		}
		if m.CompletedAt.After(last) {
			last = m.CompletedAt
		}
	}
	if len(in.Listeners) == 0 {
		problem("the run lists no listener generation", &scrape, &registrations, &starts, &clean, &reaped)
	}
	for _, instance := range in.Listeners {
		if _, ok := windows[instance]; !ok {
			problem(fmt.Sprintf("listener generation %s has no complete read in the settled cut", instance), &scrape, &registrations, &starts, &clean, &reaped)
		}
	}
	for instance := range windows {
		if !slices.Contains(in.Listeners, instance) {
			problem(fmt.Sprintf("the settled cut reads listener generation %s, which the run does not list", instance), &scrape, &registrations, &starts, &clean, &reaped)
		}
	}
	if in.Ledger.Registrations == nil || in.Ledger.Stops == nil || in.Ledger.Sessions == nil {
		problem("the session driver's whole-run ledger of registrations and stops is absent", &registrations, &starts, &clean, &reaped)
	}

	place := func(instance string, from, to time.Time) int {
		w, ok := windows[instance]
		switch {
		case !ok || from.IsZero() || !to.IsZero() && to.Before(from):
			return 0
		case !to.IsZero() && to.Before(w.from):
			return -1
		case from.After(w.to):
			return 1
		}
		return 0
	}
	placeAll := func(instances []string, from, to time.Time) int {
		where := place(instances[0], from, to)
		for _, instance := range instances[1:] {
			if place(instance, from, to) != where {
				return 0
			}
		}
		return where
	}
	countAt := func(c *count, instances []string, from, to time.Time, act string) {
		switch placeAll(instances, from, to) {
		case -1:
			c.value++
		case 0:
			problem(act+" lies during its listener's read in the settled cut", c)
		}
	}
	possible := func(c *count, reason string, instances []string, from, to time.Time) {
		if placeAll(instances, from, to) != 1 {
			problem(reason, c)
		}
	}

	type answerKey struct {
		session, instance string
		at                time.Time
	}
	answers := map[answerKey]RegistrationTranscript{}
	var moments []moment
	for i := range in.Ledger.Registrations {
		r := &in.Ledger.Registrations[i]
		if r.SessionID == "" || r.ListenerInstance == "" || r.SentAt.IsZero() || r.At.Before(r.SentAt) {
			problem(fmt.Sprintf("session %q's registration answered at %s has no listener or sending time", r.SessionID, r.At.Format(time.RFC3339Nano)), &registrations, &starts)
			continue
		}
		key := answerKey{r.SessionID, r.ListenerInstance, r.At.UTC()}
		if _, duplicate := answers[key]; duplicate {
			problem(fmt.Sprintf("the whole-run record repeats session %s's registration at %s", r.SessionID, r.At.Format(time.RFC3339Nano)), &registrations, &starts)
			continue
		}
		answers[key] = *r
		moments = append(moments, moment{session: r.SessionID, at: r.At, registration: r})
		if !r.RequestRecorded {
			problem(fmt.Sprintf("session %s's registration at %s records no request labels", r.SessionID, r.At.Format(time.RFC3339Nano)), &registrations)
			continue
		}
		pair := [2]string{strings.TrimSpace(r.Plugin), strings.TrimSpace(r.PluginVersion)}
		switch r.Status {
		case http.StatusOK:
			resume := "no"
			if r.ResumePresent {
				resume = "yes"
			}
			switch place(r.ListenerInstance, r.SentAt, r.At) {
			case -1:
				if counts[pair] == nil {
					counts[pair] = map[string]float64{}
				}
				counts[pair][resume]++
			case 0:
				pairProblem(pair, fmt.Sprintf("session %s's registration at %s straddles that generation's read in the settled cut", r.SessionID, r.ListenerInstance))
			}
		case 0:
			if place(r.ListenerInstance, r.SentAt, time.Time{}) != 1 {
				pairProblem(pair, fmt.Sprintf("session %s's registration at %s sent at %s has no answer", r.SessionID, r.ListenerInstance, r.SentAt.Format(time.RFC3339Nano)))
			}
		}
	}
	for _, session := range in.Ledger.Sessions {
		for _, span := range session.Listeners {
			if r, ok := answers[answerKey{session.SessionID, span.Instance, span.From.UTC()}]; !ok || r.Status != http.StatusOK {
				problem(fmt.Sprintf("session %s's ledger span at %s from %s has no accepted transcript", session.SessionID, span.Instance, span.From.Format(time.RFC3339Nano)), &registrations, &starts)
			}
		}
	}
	for i := range in.Ledger.Stops {
		s := &in.Ledger.Stops[i]
		if s.SessionID == "" || s.ListenerInstance == "" || s.StartedAt.IsZero() || s.Delete.AnsweredAt.Before(s.StartedAt) {
			problem(fmt.Sprintf("session %q's stop has no listener or answer time", s.SessionID), &starts, &clean)
			continue
		}
		moments = append(moments, moment{session: s.SessionID, at: s.Delete.AnsweredAt, stop: s})
	}
	confirmed, unconfirmed, reapProblems := trafficLedgerReaps(in.Events)
	for _, reason := range reapProblems {
		problem(reason, &reaped)
	}
	for i := range confirmed {
		moments = append(moments, moment{session: confirmed[i].SessionID, at: *confirmed[i].GoneAt, reap: &confirmed[i]})
	}
	for i := range unconfirmed {
		moments = append(moments, moment{session: unconfirmed[i].SessionID, at: unconfirmed[i].HeldAt, unreaped: &unconfirmed[i]})
	}
	slices.SortStableFunc(moments, func(a, b moment) int {
		return cmp.Or(strings.Compare(a.session, b.session), a.at.Compare(b.at))
	})

	states := map[string]*state{}
	for _, m := range moments {
		s := states[m.session]
		if s == nil {
			s = &state{}
			states[m.session] = s
		}
		switch {
		case m.registration != nil:
			r := m.registration
			if r.Status != http.StatusOK {
				switch {
				case s.stopReason != "":
					possible(&starts, s.stopReason, []string{r.ListenerInstance}, r.SentAt, time.Time{})
				case !s.present:
					// A refusal can follow the entry write (answerRegistration), and a native write can
					// land after its caller's bounded wait answered.
					if s.writeReason == "" {
						s.writeReason = fmt.Sprintf("session %s's registration at %s answered %d does not show whether its entry write landed", r.SessionID, r.ListenerInstance, r.Status)
						s.writeFrom = r.SentAt
					}
					if !slices.Contains(s.writeInstances, r.ListenerInstance) {
						s.writeInstances = append(s.writeInstances, r.ListenerInstance)
					}
				}
				continue
			}
			switch {
			case s.stopReason != "":
				possible(&starts, s.stopReason, []string{r.ListenerInstance}, r.SentAt, r.At)
			case s.writeReason != "":
				// Exactly one write found no registration: the later reads the earlier's entry, or the
				// earlier's late write loses its revision to the later's.
				countAt(&starts, append(s.writeInstances, r.ListenerInstance), s.writeFrom, r.At, "session "+r.SessionID+"'s start")
			case !s.present:
				countAt(&starts, []string{r.ListenerInstance}, r.SentAt, r.At, "session "+r.SessionID+"'s start")
			}
			*s = state{present: true}
		case m.stop != nil:
			stop := m.stop
			instances := []string{stop.ListenerInstance}
			switch {
			case stop.Delete.Status != http.StatusOK || stop.Deleted == nil:
				reason := fmt.Sprintf("session %s's stop at %s answered %d with no delete outcome", stop.SessionID, stop.ListenerInstance, stop.Delete.Status)
				if !s.present && s.stopReason == "" && s.writeReason == "" {
					continue
				}
				possible(&clean, reason, instances, stop.StartedAt, time.Time{})
				if s.writeReason != "" {
					possible(&starts, s.writeReason, s.writeInstances, s.writeFrom, time.Time{})
				}
				*s = state{stopReason: reason}
			case *stop.Deleted:
				switch {
				case s.stopReason != "":
					possible(&clean, s.stopReason, instances, stop.StartedAt, stop.Delete.AnsweredAt)
				case s.writeReason != "":
					possible(&clean, s.writeReason, instances, stop.StartedAt, stop.Delete.AnsweredAt)
					possible(&starts, s.writeReason, s.writeInstances, s.writeFrom, stop.Delete.AnsweredAt)
				case s.present:
					countAt(&clean, instances, stop.StartedAt, stop.Delete.AnsweredAt, "session "+stop.SessionID+"'s clean stop")
				}
				*s = state{}
			default:
				switch {
				case s.writeReason != "":
					countAt(&starts, s.writeInstances, s.writeFrom, stop.Delete.AnsweredAt, "session "+stop.SessionID+"'s start")
				case !s.present && s.stopReason == "":
					problem(fmt.Sprintf("session %s's stop at %s kept a registration the record does not hold standing", stop.SessionID, stop.ListenerInstance), &starts)
				}
				*s = state{present: true}
			}
		case m.reap != nil:
			r := m.reap
			if !s.present || s.stopReason != "" || s.writeReason != "" {
				problem(fmt.Sprintf("session %s's confirmed reap follows no registration the record holds standing", r.SessionID), &reaped)
			}
			switch {
			case !first.IsZero() && r.GoneAt.Before(first):
				reaped.value++
			case last.IsZero() || !r.HeldAt.After(last):
				problem(fmt.Sprintf("session %s's reap may lie during the settled cut's reads", r.SessionID), &reaped)
			}
			*s = state{}
		case m.unreaped != nil:
			if s.present {
				*s = state{stopReason: fmt.Sprintf("session %s, which reap_sessions silenced, has no confirmed reap", m.session)}
			}
		}
	}
	for _, session := range slices.Sorted(maps.Keys(states)) {
		s := states[session]
		if s.writeReason != "" {
			possible(&starts, s.writeReason, s.writeInstances, s.writeFrom, time.Time{})
		}
	}

	for _, event := range in.Events {
		if event.Name != registrationRefusalEvent || !last.IsZero() && event.StartedAt.After(last) {
			continue
		}
		var cause string
		var refused []RefusalAnswer
		if err := trafficLedgerField(event, "cause", &cause); err != nil {
			problem(fmt.Sprintf("registration_refusal at %s names no readable cause: %v", event.StartedAt.Format(time.RFC3339Nano), err), &registrations, &starts)
			continue
		}
		if err := trafficLedgerField(event, "answers", &refused); err != nil {
			problem(fmt.Sprintf("registration_refusal %s at %s has no readable answers: %v", cause, event.StartedAt.Format(time.RFC3339Nano), err), &registrations, &starts)
			continue
		}
		for _, answer := range refused {
			switch {
			case answer.Status == http.StatusOK || answer.Status == 0:
				problem(fmt.Sprintf("registration_refusal %s's raw registration of session %s answered %d records neither its request labels nor its entry write", cause, answer.SessionID, answer.Status), &registrations, &starts, &clean)
			case cause == "no_grant" && answer.Status == http.StatusServiceUnavailable:
				// The consumer's create refuses no_grant before registerPass writes the interest row or the entry.
			default:
				problem(fmt.Sprintf("registration_refusal %s's raw registration of session %s answered %d is not shown to precede the entry write", cause, answer.SessionID, answer.Status), &starts)
			}
		}
	}

	value := func(series string, labels map[string]string, n float64, reasons []string) HarnessValue {
		h := HarnessValue{Program: cmdListener, Series: series, Labels: labels}
		if len(reasons) > 0 {
			h.Reason = strings.Join(reasons, "; ")
		} else {
			h.Value = new(n)
		}
		return h
	}
	pairs := make([][2]string, 0, len(counts))
	for pair := range counts {
		pairs = append(pairs, pair)
	}
	slices.SortFunc(pairs, func(a, b [2]string) int { return cmp.Or(strings.Compare(a[0], b[0]), strings.Compare(a[1], b[1])) })
	out := make([]HarnessValue, 0, len(pairs)*3+4)
	for _, pair := range pairs {
		reasons := append(slices.Clone(registrations.reasons), pairReasons[pair]...)
		for _, resume := range declaredLabels["envoy_registrations_total"]["resume"].values {
			out = append(out, value("envoy_registrations_total", map[string]string{"plugin": pair[0], "plugin_version": pair[1], "resume": resume}, counts[pair][resume], reasons))
		}
	}
	out = append(out, value("envoy_session_starts_total", nil, starts.value, starts.reasons))
	for _, how := range declaredLabels[sessionEndsSeries]["how"].values {
		c := scrape
		switch how {
		case "clean_stop":
			c = clean
		case "reaped":
			c = reaped
		}
		out = append(out, value(sessionEndsSeries, map[string]string{"how": how}, c.value, c.reasons))
	}
	return out, problems
}

func trafficLedgerField(event EventRecord, name string, into any) error {
	raw, ok := event.Fields[name]
	if !ok || raw == nil {
		return fmt.Errorf("no field %s", name)
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, into)
}

// trafficLedgerReaps confirms a reap only with both the gone read and the consumer's DELETED
// advisory, the evidence COUNTERS.md names for the reaped lifecycle count.
func trafficLedgerReaps(events []EventRecord) (confirmed, unconfirmed []reapedSession, problems []string) {
	type key struct {
		session string
		held    time.Time
	}
	silenced := map[key]reapedSession{}
	ok := map[key]bool{}
	for _, event := range events {
		if event.Name != reapSessionsEvent {
			continue
		}
		var sessions []reapedSession
		if err := trafficLedgerField(event, "silenced", &sessions); err != nil {
			problems = append(problems, fmt.Sprintf("reap_sessions at %s has no readable silenced sessions: %v", event.StartedAt.Format(time.RFC3339Nano), err))
			continue
		}
		for _, s := range sessions {
			if s.SessionID == "" || s.HeldAt.IsZero() {
				problems = append(problems, "a session reap_sessions silenced names no session or hold time")
				continue
			}
			k := key{s.SessionID, s.HeldAt.UTC()}
			if _, seen := silenced[k]; !seen {
				silenced[k] = s
			}
			if s.Gone == nil && s.GoneAt == nil && s.ConsumerDeleted == nil {
				continue
			}
			state, named := "", false
			if s.Gone != nil {
				state, named = s.Gone.names()
			}
			advisory := s.ConsumerDeleted
			switch {
			case !named || state != registryGone || s.GoneAt == nil || s.GoneAt.Before(s.HeldAt):
				problems = append(problems, fmt.Sprintf("session %s has no timed registry read that names it gone", s.SessionID))
			case advisory == nil || advisory.Consumer != sessionConsumerNamePrefix+s.SessionID || advisory.Stream != bus.Stream || advisory.Action != "delete" || advisory.Timestamp.Before(s.HeldAt):
				problems = append(problems, fmt.Sprintf("session %s has no matching consumer deletion advisory", s.SessionID))
			default:
				silenced[k], ok[k] = s, true
			}
		}
	}
	keys := make([]key, 0, len(silenced))
	for k := range silenced {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b key) int { return cmp.Or(strings.Compare(a.session, b.session), a.held.Compare(b.held)) })
	for _, k := range keys {
		if ok[k] {
			confirmed = append(confirmed, silenced[k])
			continue
		}
		unconfirmed = append(unconfirmed, silenced[k])
		problems = append(problems, fmt.Sprintf("session %s, which reap_sessions silenced, has no confirmed reap", k.session))
	}
	return confirmed, unconfirmed, problems
}
