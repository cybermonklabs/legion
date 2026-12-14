package envoyload

// binding.go is H10's binding moves (COUNTERS.md, "Binding moves"). It joins each relay start a
// gain made to its bind record by bind_id, never by the order of the lines, and applies R1's rule:
// under holder each relay the gain starts counts, under same none counts, and under none a relay
// counts where its consumer was created before the process's start or has delivered a message.
// That count is the harness's value of the binding series, which CompareSeries compares within 1%,
// never the harness's own binding moves. It checks each bind record and each joined start against
// the harness's own observations: the binding reads around the judgment (reads_binding.go), the
// servers' consumer info of each moved session's consumer after its start, the consumer
// advisories and the delivery tap, with the clock margin of 1 s plus the largest offset the run's
// /varz reads measured. Beside the count it reports the harness's true, false and missed binding
// moves, which the judge does not judge, and gives receipts.go each start's true move
// (BindingMoves). It fills comparison.binding, registers the readers of events.binding-rule and
// events.bind-records, which judge the section again from its fields, and makes the copies of
// h-v-events' never-relayed control that change the bind records or R1's count.

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// The branches of a bind record and the sources of its judging read's time (cmd/listener's
// relay_log.go).
const (
	bindHolder         = "holder"
	bindSame           = "same"
	bindNone           = "none"
	readAtConsumerInfo = "consumer_info"
	readAtStreamInfo   = "stream_info"
)

// bindingSeries is the series R1's count is the harness's value of, with its kind label.
const bindingSeries = "envoy_session_relay_moves_total"

// The rules a bind record's checks name: the holder evidence against the reads around the
// judgment, which a holder record must meet; whether those reads show one other process holding
// the binding throughout, which a none or a same record must not meet; whether a same record
// follows an earlier bind of its process; and a joined start's carried creation time and
// delivered count.
const (
	bindRuleHolderEvidence = "holder-evidence"
	bindRuleNoOtherHolder  = "no-other-holder-throughout"
	bindRuleSameFollows    = "same-follows-earlier-bind"
	bindRuleStartCreation  = "start-creation"
	bindRuleStartDelivered = "start-delivered"
)

// BindingMoveCount is R1's binding count and the harness's own binding moves, from the relay log
// records alone: Rule, R1's rule over each bind record and the relay starts joined to it by
// bind_id; True, the relay starts whose session's previous relay ran in another process of the
// same machine; False, the starts R1's rule counted with no such previous relay; Missed, the true
// moves it did not count; TrueMoveRelays, the relay id of each true move's start; and Unjoined, the
// relay id of each start of a gain whose bind_id names no bind record of its process, which R1's
// rule cannot count.
type BindingMoveCount struct {
	Rule, True, False, Missed int
	TrueMoveRelays            map[string]bool
	Unjoined                  []string
}

// BindingMoves is R1's count and the harness's true, false and missed binding moves of records,
// every listener generation's relay log records in any order.
func BindingMoves(records []RelayRecord) BindingMoveCount {
	located := make([]LocatedRecord, len(records))
	for i, r := range records {
		located[i] = LocatedRecord{RelayRecord: r}
	}
	count := BindingMoveCount{TrueMoveRelays: map[string]bool{}}
	for _, j := range judgeStarts(located) {
		if j.gain && j.bind == nil {
			count.Unjoined = append(count.Unjoined, j.start.RelayID)
		}
		if j.counted {
			count.Rule++
		}
		if j.trueMove {
			count.True++
			count.TrueMoveRelays[j.start.RelayID] = true
		}
		switch {
		case j.counted && !j.trueMove:
			count.False++
		case j.trueMove && !j.counted:
			count.Missed++
		}
	}
	return count
}

// startJudgment is one relay start: whether it is a true binding move, whether a gain made it (it
// names a bind id), the bind record of its process that id names, nil for none, and whether R1's
// rule counts it.
type startJudgment struct {
	start    LocatedRecord
	trueMove bool
	gain     bool
	bind     *LocatedRecord
	counted  bool
}

// judgeStarts judges each relay start of records in the order of the records' times: a session's
// previous relay is its latest start before this one.
func judgeStarts(records []LocatedRecord) []startJudgment {
	ordered := slices.Clone(records)
	slices.SortStableFunc(ordered, func(a, b LocatedRecord) int { return a.At.Compare(b.At) })
	binds := map[string]LocatedRecord{}
	for _, r := range ordered {
		if r.Event == relayEventBind {
			binds[r.BindID] = r
		}
	}
	previous := map[string]LocatedRecord{}
	var out []startJudgment
	for _, r := range ordered {
		if r.Event != relayEventStart {
			continue
		}
		j := startJudgment{start: r, gain: r.BindID != ""}
		if p, ok := previous[r.SessionID]; ok {
			j.trueMove = p.RelayID != r.RelayID && p.MachineID == r.MachineID && p.ProcessID != r.ProcessID
		}
		previous[r.SessionID] = r
		if b, ok := binds[r.BindID]; j.gain && ok && b.ProcessID == r.ProcessID && b.ProcessStart != nil && r.ConsumerCreated != nil && r.ConsumerDelivered != nil {
			j.bind = &b
			j.counted = ruleCounts(b.Branch, *b.ProcessStart, *r.ConsumerCreated, *r.ConsumerDelivered)
		}
		out = append(out, j)
	}
	return out
}

// ruleCounts is R1's rule for one start of a gain of a bind of branch, by a process that started
// at processStart, whose consumer was created at created and had delivered delivered.
func ruleCounts(branch string, processStart, created time.Time, delivered uint64) bool {
	switch branch {
	case bindHolder:
		return true
	case bindNone:
		return created.Before(processStart) || delivered > 0
	}
	return false
}

// BindingProcess is one listener process generation as the driver records it: its instance, its
// machine id, the process id its relay log records carry, and when the driver saw it stop, on the
// harness's clock, nil while it runs.
type BindingProcess struct {
	Instance  string
	MachineID string
	ProcessID string
	StoppedAt *time.Time
}

// BindingConsumerRead is the servers' consumer info of a moved session's consumer, which the
// harness reads after the session's relay start: the consumer, when the answer came on the
// harness's clock, and the consumer's creation time on the server's clock.
type BindingConsumerRead struct {
	Consumer   string
	AnsweredAt time.Time
	Created    time.Time
}

// BindingEvidence is what the binding comparison reads: every listener generation's relay log
// records with their lines; each listener process; the binding reads; the servers' consumer info
// of each moved session's consumer; the consumer advisories; the delivery tap's deliveries, with
// TapErr where the tap is incomplete; and the binding series' value the listeners served over the
// run, summed, nil where no scrape gave it.
type BindingEvidence struct {
	Records    []LocatedRecord
	Processes  []BindingProcess
	Reads      BindingReads
	Consumers  []BindingConsumerRead
	Advisories []AdvisoryObservation
	Deliveries []PulledDelivery
	TapErr     error
	Series     *float64
}

// BindingComparison is comparison-v1's binding: each bind record with its checks and the starts
// joined to it, each start of a gain whose bind id no bind record holds, R1's count and the
// series' value, the harness's true, false and missed binding moves, the clock margin, whether
// every binding read was answered whole and the clock measured, each delivery the delivery tap
// left between generations of its consumer, and the verdict.
type BindingComparison struct {
	Binds              []BindRecordCheck     `json:"binds"`
	UnjoinedStarts     []BindUnjoinedStart   `json:"unjoined_starts"`
	RuleCount          int                   `json:"rule_count"`
	SeriesValue        *float64              `json:"series_value"`
	TrueMoves          int                   `json:"true_moves"`
	FalseMoves         int                   `json:"false_moves"`
	MissedMoves        int                   `json:"missed_moves"`
	Clock              BindingClock          `json:"clock"`
	ReadsComplete      bool                  `json:"reads_complete"`
	BetweenGenerations []DeliveryBetweenGens `json:"deliveries_between_generations"`
	Verdict            RowVerdict            `json:"verdict"`
}

// DeliveryBetweenGens is a delivery the delivery tap left between generations of its consumer
// (ObservePulledDeliveries): its consumer, the generations it can be of, its sequences, delivery
// count and stored time, the listener whose inbox prefix took it and when the tap took it. A
// start's carried consumer_delivered counts it toward its upper bound alone (checkDelivered).
type DeliveryBetweenGens struct {
	Consumer    string    `json:"consumer"`
	Generations []int     `json:"generations"`
	StreamSeq   uint64    `json:"stream_seq"`
	ConsumerSeq uint64    `json:"consumer_seq"`
	Delivered   uint64    `json:"delivered"`
	Stored      time.Time `json:"stored"`
	Listener    string    `json:"listener"`
	Taken       time.Time `json:"taken"`
}

// BindProcessIDs is comparison-v1's process_ids of a bind record's process.
type BindProcessIDs struct {
	MachineID  string  `json:"machine_id"`
	ProcessID  *string `json:"process_id"`
	InstanceID string  `json:"instance_id"`
}

// BindRecordCheck is one bind record as comparison-v1 holds it: its fields, whether the read that
// matched its holder evidence named its holder ambiguously, its checks, the starts joined to it,
// and its line.
type BindRecordCheck struct {
	BindID               string         `json:"bind_id"`
	Process              BindProcessIDs `json:"process"`
	Branch               string         `json:"branch"`
	HolderPushBound      *bool          `json:"holder_push_bound"`
	HolderDeliverSubject *string        `json:"holder_deliver_subject"`
	HolderCreated        *time.Time     `json:"holder_created"`
	DeliverSubject       string         `json:"deliver_subject"`
	ProcessStart         time.Time      `json:"process_start"`
	ReadAt               *time.Time     `json:"read_at"`
	ReadAtSource         *string        `json:"read_at_source"`
	AmbiguousHolder      bool           `json:"ambiguous_holder"`
	Checks               []BindCheck    `json:"checks"`
	Starts               []BindStart    `json:"starts"`
	Line                 RecordLine     `json:"line"`
}

// BindCheck is one rule's check of a bind record or of a start joined to it.
type BindCheck struct {
	Rule    string     `json:"rule"`
	Verdict RowVerdict `json:"verdict"`
	Detail  string     `json:"detail"`
}

// BindStart is one relay start joined to its bind: what it carries, whether R1's rule counts it,
// the server's creation time of its consumer read after it (nil where no read can be compared),
// and the delivery tap's deliveries of its consumer before the judging read less the margin and
// by the start (nil where the tap gives no count).
type BindStart struct {
	RelayID                string     `json:"relay_id"`
	SessionID              string     `json:"session_id"`
	ConsumerCreated        time.Time  `json:"consumer_created"`
	ConsumerDelivered      uint64     `json:"consumer_delivered"`
	MoveCounted            bool       `json:"move_counted"`
	CountedByRule          bool       `json:"counted_by_rule"`
	ServerCreated          *time.Time `json:"server_created"`
	TapDeliveredBeforeRead *uint64    `json:"tap_delivered_before_read"`
	TapDeliveredByStart    *uint64    `json:"tap_delivered_by_start"`
}

// BindUnjoinedStart is a start of a gain whose bind id names no bind record of its process.
type BindUnjoinedStart struct {
	RelayID   string     `json:"relay_id"`
	SessionID string     `json:"session_id"`
	BindID    string     `json:"bind_id"`
	Line      RecordLine `json:"line"`
}

// CompareBinding is the binding comparison of ev.
func CompareBinding(ev BindingEvidence) BindingComparison {
	clock, measured := ev.Reads.Clock(), ev.Reads.clockMeasured()
	c := BindingComparison{Binds: []BindRecordCheck{}, UnjoinedStarts: []BindUnjoinedStart{}, SeriesValue: ev.Series, Clock: clock, ReadsComplete: ev.Reads.Complete() && measured,
		BetweenGenerations: []DeliveryBetweenGens{}}
	for _, d := range ev.Deliveries {
		if len(d.Generations) > 1 {
			c.BetweenGenerations = append(c.BetweenGenerations, DeliveryBetweenGens{Consumer: d.Consumer, Generations: d.Generations, StreamSeq: d.StreamSeq,
				ConsumerSeq: d.ConsumerSeq, Delivered: d.Delivered, Stored: d.Stored, Listener: d.Listener.InstanceID, Taken: d.Reply.Taken})
		}
	}
	var binds []LocatedRecord
	for _, r := range ev.Records {
		if r.Event == relayEventBind {
			binds = append(binds, r)
		}
	}
	slices.SortStableFunc(binds, func(a, b LocatedRecord) int { return a.At.Compare(b.At) })
	index := map[string]int{}
	for _, b := range binds {
		index[b.BindID] = len(c.Binds)
		c.Binds = append(c.Binds, ev.checkBind(b, measured))
	}
	for _, j := range judgeStarts(ev.Records) {
		if j.counted {
			c.RuleCount++
		}
		if j.trueMove {
			c.TrueMoves++
		}
		switch {
		case j.counted && !j.trueMove:
			c.FalseMoves++
		case j.trueMove && !j.counted:
			c.MissedMoves++
		}
		switch {
		case j.gain && j.bind == nil:
			c.UnjoinedStarts = append(c.UnjoinedStarts, BindUnjoinedStart{RelayID: j.start.RelayID, SessionID: j.start.SessionID, BindID: j.start.BindID, Line: j.start.Line})
		case j.gain:
			b := &c.Binds[index[j.bind.BindID]]
			start, checks := ev.checkStart(j, clock, measured)
			b.Starts = append(b.Starts, start)
			b.Checks = append(b.Checks, checks...)
		}
	}
	for i := range c.Binds {
		if c.Binds[i].Branch == bindSame {
			verdict, detail := sameFollows(c.Binds, i)
			c.Binds[i].Checks = append(c.Binds[i].Checks, BindCheck{Rule: bindRuleSameFollows, Verdict: verdict, Detail: detail})
		}
	}
	series := ClauseVerdict{Status: ClauseIncomplete, Detail: "no served value of the binding series"}
	if c.SeriesValue != nil {
		j := JudgeSeries(SeriesEvidence{Class: ClassOrdinaryCounter, Program: c.SeriesValue, Harness: new(float64(c.RuleCount))})
		series.Status, _ = rowStatus(j.Verdict)
		series.Detail = "the binding series against R1's count: " + j.Reason
	}
	c.Verdict = rowOf(worstVerdict("binding", []ClauseVerdict{bindRecordsVerdict(c), bindingRuleVerdict(c, nil), series}).Status)
	return c
}

// HarnessValue is R1's count as the harness's value of the binding series, with no value where a
// start of a gain joins no bind record.
func (c BindingComparison) HarnessValue() HarnessValue {
	v := HarnessValue{Program: cmdListener, Series: bindingSeries, Labels: map[string]string{"kind": "binding"}}
	if len(c.UnjoinedStarts) > 0 {
		v.Reason = fmt.Sprintf("%d relay starts of a gain name a bind id no bind record holds, so R1's rule cannot count them", len(c.UnjoinedStarts))
		return v
	}
	v.Value = new(float64(c.RuleCount))
	return v
}

// clockMeasured is whether some /varz read of rs was answered, so that the clock margin rests on
// a measured offset.
func (rs BindingReads) clockMeasured() bool {
	for _, r := range rs {
		for _, v := range r.Varz {
			if v.Error == nil && v.AnsweredAt != nil && v.Now != nil {
				return true
			}
		}
	}
	return false
}

// rowOf is the verdict a clause status gives a section of the record.
func rowOf(status ClauseStatus) RowVerdict {
	switch status {
	case ClausePass:
		return RowPass
	case ClauseFail:
		return RowFail
	case ClauseNotAvailable:
		return RowNotAvailable
	}
	return RowIncomplete
}

// instanceOf is the instance of the process a record names: the logger's own, else the driver's
// record of that process.
func (ev BindingEvidence) instanceOf(r RelayRecord) string {
	if r.Instance != "" {
		return r.Instance
	}
	for _, p := range ev.Processes {
		if p.ProcessID == r.ProcessID {
			return p.Instance
		}
	}
	return ""
}

// checkBind is bind's record with the checks the reads around its judgment give.
func (ev BindingEvidence) checkBind(bind LocatedRecord, measured bool) BindRecordCheck {
	b := BindRecordCheck{BindID: bind.BindID, Process: BindProcessIDs{MachineID: bind.MachineID, ProcessID: optionalProcess(bind.ProcessID), InstanceID: ev.instanceOf(bind.RelayRecord)},
		Branch: bind.Branch, DeliverSubject: bind.DeliverSubject, ReadAt: bind.ReadAt, Checks: []BindCheck{}, Starts: []BindStart{}, Line: bind.Line}
	if bind.HolderPushBound != nil {
		b.HolderPushBound, b.HolderDeliverSubject, b.HolderCreated = bind.HolderPushBound, new(bind.HolderDeliverSubject), bind.HolderCreated
	}
	if bind.ProcessStart != nil {
		b.ProcessStart = *bind.ProcessStart
	}
	if bind.ReadAtSource != "" {
		b.ReadAtSource = new(bind.ReadAtSource)
	}
	rules := []string{bindRuleNoOtherHolder}
	if bind.Branch == bindHolder {
		rules = []string{bindRuleHolderEvidence, bindRuleNoOtherHolder}
	}
	before, after, missing := ev.readsAround(bind.RelayRecord)
	if !measured {
		missing = "no /varz read of the run measured the clock offset, so no time of the record can be compared"
	}
	for _, rule := range rules {
		check := BindCheck{Rule: rule, Verdict: RowIncomplete, Detail: missing}
		switch {
		case missing != "":
		case rule == bindRuleHolderEvidence:
			check.Verdict, check.Detail, b.AmbiguousHolder = ev.holderEvidence(bind.RelayRecord, b.Process.InstanceID, before, after)
		default:
			check.Verdict, check.Detail = ev.noOtherHolder(bind.RelayRecord, b.Process.InstanceID, before, after)
		}
		b.Checks = append(b.Checks, check)
	}
	return b
}

// durableOf is r's read of machine's binding durable, and whether r holds an answered one placed
// on the server's clock by its answer's timestamp.
func (r BindingRead) durableOf(machine string) (BindingDurableRead, bool) {
	i := slices.IndexFunc(r.Durables, func(d BindingDurableRead) bool { return d.MachineID == machine })
	if i < 0 {
		return BindingDurableRead{}, false
	}
	d := r.Durables[i]
	return d, d.Error == nil && d.AnswerTimestamp != nil
}

// readsAround is the binding reads around bind's judgment, by the durable's answer timestamps on
// the server's clock: the last read before the judging read's time and the first after it, or,
// where that time is a stream info read's after a not-found answer, the last read before the
// process's start and the first after that time. It names why where they are not known: a missing
// read on either side, a read between them that cannot be placed, or a read of them whose /connz
// was not answered whole.
func (ev BindingEvidence) readsAround(bind RelayRecord) (BindingRead, BindingRead, string) {
	if bind.ReadAt == nil || bind.ProcessStart == nil {
		return BindingRead{}, BindingRead{}, "the bind names no judging read or no process start"
	}
	from, to := *bind.ReadAt, *bind.ReadAt
	if bind.ReadAtSource == readAtStreamInfo {
		from = *bind.ProcessStart
	}
	before, after := -1, -1
	for i, r := range ev.Reads {
		d, placed := r.durableOf(bind.MachineID)
		switch {
		case !placed:
		case d.AnswerTimestamp.Before(from):
			before = i
		case d.AnswerTimestamp.After(to) && after < 0:
			after = i
		}
	}
	switch {
	case before < 0:
		return BindingRead{}, BindingRead{}, fmt.Sprintf("no binding read of %s's durable answered before %s", bind.MachineID, from.Format(time.RFC3339Nano))
	case after < 0:
		return BindingRead{}, BindingRead{}, fmt.Sprintf("no binding read of %s's durable answered after %s", bind.MachineID, to.Format(time.RFC3339Nano))
	}
	for i := before + 1; i < after; i++ {
		if _, placed := ev.Reads[i].durableOf(bind.MachineID); !placed {
			return BindingRead{}, BindingRead{}, fmt.Sprintf("the binding read started at %s has no answer of %s's durable, so the reads around the judgment are not known",
				ev.Reads[i].StartedAt.Format(time.RFC3339Nano), bind.MachineID)
		}
	}
	for _, i := range []int{before, after} {
		for _, c := range ev.Reads[i].Connz {
			if c.Error != nil {
				return BindingRead{}, BindingRead{}, fmt.Sprintf("the binding read started at %s has no whole /connz of %s", ev.Reads[i].StartedAt.Format(time.RFC3339Nano), c.Server)
			}
		}
	}
	return ev.Reads[before], ev.Reads[after], ""
}

// The ways a read names the holder of the binding against a recording process.
const (
	holderOther     = "other"
	holderOwn       = "own"
	holderAmbiguous = "ambiguous"
)

// holderIn is how read r names the holder of machine's binding against the recording process
// own: another process's one connection on the durable's deliver subject, only the recording
// process's own connections, or none or more than one (ambiguous); with the holder's instance.
func holderIn(r BindingRead, machine, own string) (string, string) {
	d, _ := r.durableOf(machine)
	holders := r.Holders(d.DeliverSubject)
	mine := 0
	for _, h := range holders {
		if own != "" && h.Instance == own {
			mine++
		}
	}
	switch {
	case len(holders) > 0 && mine == len(holders):
		return holderOwn, own
	case len(holders) == 1 && holders[0].Instance != "":
		return holderOther, holders[0].Instance
	}
	return holderAmbiguous, ""
}

// holderEvidence checks a holder record: its evidence matches the durable as one of the reads
// around the judgment saw it, push-bound with the same deliver subject and creation time, and in
// that read a connection of another process held the binding. A matching read that names no
// connection on the deliver subject, or more than one, names the holder ambiguously, and the
// record agrees; one that names only the recording process's connections does not.
func (ev BindingEvidence) holderEvidence(bind RelayRecord, own string, reads ...BindingRead) (RowVerdict, string, bool) {
	if bind.HolderPushBound == nil || !*bind.HolderPushBound || bind.HolderCreated == nil {
		return RowFail, "a holder record whose evidence names no push-bound durable", false
	}
	matched, ambiguous := false, ""
	for _, r := range reads {
		d, _ := r.durableOf(bind.MachineID)
		if !d.Found || !d.PushBound || d.DeliverSubject != bind.HolderDeliverSubject || d.Created == nil || !d.Created.Equal(*bind.HolderCreated) {
			continue
		}
		matched = true
		switch kind, holder := holderIn(r, bind.MachineID, own); kind {
		case holderOther:
			return RowPass, fmt.Sprintf("the read started at %s saw the durable as the evidence names it, held by %s", r.StartedAt.Format(time.RFC3339Nano), holder), false
		case holderAmbiguous:
			ambiguous = r.StartedAt.Format(time.RFC3339Nano)
		}
	}
	switch {
	case !matched:
		return RowFail, fmt.Sprintf("its evidence (push-bound, deliver subject %s, created %s) matches the push-bound durable in neither read around the judgment",
			bind.HolderDeliverSubject, bind.HolderCreated.Format(time.RFC3339Nano)), false
	case ambiguous != "":
		return RowPass, fmt.Sprintf("the read started at %s saw the durable as the evidence names it with no connection, or more than one, on its deliver subject: the holder is ambiguous", ambiguous), true
	}
	return RowFail, fmt.Sprintf("in the reads that match its evidence the only connections on the deliver subject are the recording process %s's own", own), false
}

// noOtherHolder is whether the reads around bind's judgment leave room for a judgment that found
// no other holder: it fails where both show the same other process holding the binding, the
// durable's creation time is the same in both, and that process neither stopped nor wrote a
// relay end of cause binding_lost between them. A none record and a same record must pass it.
func (ev BindingEvidence) noOtherHolder(bind RelayRecord, own string, before, after BindingRead) (RowVerdict, string) {
	db, _ := before.durableOf(bind.MachineID)
	da, _ := after.durableOf(bind.MachineID)
	switch {
	case !db.Found || !db.PushBound || !da.Found || !da.PushBound:
		return RowPass, "a read around the judgment saw the durable not push-bound"
	case db.Created == nil || da.Created == nil || !db.Created.Equal(*da.Created):
		return RowPass, "the durable's creation time differs between the reads around the judgment"
	}
	kb, hb := holderIn(before, bind.MachineID, own)
	ka, ha := holderIn(after, bind.MachineID, own)
	if kb != holderOther || ka != holderOther || hb != ha {
		return RowPass, "the reads around the judgment do not both name one other process holding the binding"
	}
	from, to := db.SentAt, db.SentAt
	if da.AnsweredAt != nil {
		to = *da.AnsweredAt
	}
	for _, p := range ev.Processes {
		if p.Instance == hb && p.StoppedAt != nil && !p.StoppedAt.Before(from) && !p.StoppedAt.After(to) {
			return RowPass, fmt.Sprintf("%s, which held the binding, stopped at %s between the reads", hb, p.StoppedAt.Format(time.RFC3339Nano))
		}
	}
	for _, r := range ev.Records {
		if ev.instanceOf(r.RelayRecord) == hb && r.Event == relayEventEnd && r.Cause == "binding_lost" && !r.At.Before(from) && !r.At.After(to) {
			return RowPass, fmt.Sprintf("%s, which held the binding, wrote a binding_lost relay end at %s between the reads", hb, r.At.Format(time.RFC3339Nano))
		}
	}
	return RowFail, fmt.Sprintf("both reads around the judgment, started at %s and %s, show %s holding the binding with the creation time %s, and it neither stopped nor wrote a binding_lost relay end between them",
		before.StartedAt.Format(time.RFC3339Nano), after.StartedAt.Format(time.RFC3339Nano), hb, db.Created.Format(time.RFC3339Nano))
}

// sameFollows is whether binds[i], a same record, follows an earlier bind of its process: a bind
// record of the same process earlier in the same stream of its output.
func sameFollows(binds []BindRecordCheck, i int) (RowVerdict, string) {
	b := binds[i]
	for j, e := range binds {
		if j != i && deref(e.Process.ProcessID) == deref(b.Process.ProcessID) && e.Line.InstanceID == b.Line.InstanceID && e.Line.Stream == b.Line.Stream && e.Line.Offset < b.Line.Offset {
			return RowPass, fmt.Sprintf("it follows the bind %s of its process", e.BindID)
		}
	}
	return RowFail, "a same record with no earlier bind of its process"
}

// checkStart is the start j joined to its bind, with the checks of its carried creation time
// against the server's consumer info read after it, and of its carried delivered count against
// the delivery tap's deliveries of its consumer before the judging read less the margin (before
// the process's start less the margin, for a stream info read's time) and by the start.
func (ev BindingEvidence) checkStart(j startJudgment, clock BindingClock, measured bool) (BindStart, []BindCheck) {
	r, bind := j.start, j.bind
	s := BindStart{RelayID: r.RelayID, SessionID: r.SessionID, ConsumerCreated: *r.ConsumerCreated, ConsumerDelivered: *r.ConsumerDelivered, MoveCounted: r.MoveCounted != nil && *r.MoveCounted,
		CountedByRule: j.counted}
	consumer, _ := bus.SessionConsumerName(r.SessionID)
	creation := BindCheck{Rule: bindRuleStartCreation, Verdict: RowIncomplete}
	delivered := BindCheck{Rule: bindRuleStartDelivered, Verdict: RowIncomplete}
	if !measured {
		creation.Detail = fmt.Sprintf("relay %s: no /varz read of the run measured the clock offset", r.RelayID)
		delivered.Detail = creation.Detail
		return s, []BindCheck{creation, delivered}
	}
	margin := time.Duration(clock.MarginS * float64(time.Second))
	creation.Verdict, creation.Detail = ev.checkCreation(r.RelayRecord, consumer, margin, &s)
	delivered.Verdict, delivered.Detail = ev.checkDelivered(r.RelayRecord, bind.RelayRecord, consumer, margin, &s)
	return s, []BindCheck{creation, delivered}
}

// checkCreation compares the start's carried creation time with the servers' first consumer info
// of consumer read after the start, and keeps that read's creation time in s. A read missing, or a
// creation of the consumer the advisories show between the start and that read, leaves it
// incomplete.
func (ev BindingEvidence) checkCreation(r RelayRecord, consumer string, margin time.Duration, s *BindStart) (RowVerdict, string) {
	var read *BindingConsumerRead
	for i, c := range ev.Consumers {
		if c.Consumer == consumer && c.AnsweredAt.After(r.At) && (read == nil || c.AnsweredAt.Before(read.AnsweredAt)) {
			read = &ev.Consumers[i]
		}
	}
	if read == nil {
		return RowIncomplete, fmt.Sprintf("relay %s: no read of %s's consumer info after its relay start", r.RelayID, consumer)
	}
	for _, a := range ev.Advisories {
		if a.Event == "CREATED" && a.Consumer == consumer && a.Timestamp.After(r.At) && !a.Timestamp.After(read.AnsweredAt.Add(margin)) {
			return RowIncomplete, fmt.Sprintf("relay %s: the consumer advisories show %s created again at %s, between its relay start and the harness's read of it", r.RelayID, consumer,
				a.Timestamp.Format(time.RFC3339Nano))
		}
	}
	s.ServerCreated = new(read.Created)
	if !r.ConsumerCreated.Equal(read.Created) {
		return RowFail, fmt.Sprintf("relay %s carries the creation time %s, and the server's consumer info of %s says %s", r.RelayID, r.ConsumerCreated.Format(time.RFC3339Nano), consumer,
			read.Created.Format(time.RFC3339Nano))
	}
	return RowPass, fmt.Sprintf("relay %s carries the server's creation time of %s", r.RelayID, consumer)
}

// checkDelivered compares the start's carried delivered count with the delivery tap's deliveries
// of consumer, of the consumer generation the tap placed its last delivery by the start in, and
// keeps both bounds in s. A delivery the tap left between that generation and another counts
// toward the upper bound alone; one it left between others counts toward neither.
func (ev BindingEvidence) checkDelivered(r, bind RelayRecord, consumer string, margin time.Duration, s *BindStart) (RowVerdict, string) {
	if ev.TapErr != nil {
		return RowIncomplete, fmt.Sprintf("relay %s: the delivery tap is incomplete: %v", r.RelayID, ev.TapErr)
	}
	if bind.ReadAt == nil || bind.ProcessStart == nil {
		return RowIncomplete, fmt.Sprintf("relay %s: its bind names no judging read or no process start", r.RelayID)
	}
	read := *bind.ReadAt
	if bind.ReadAtSource == readAtStreamInfo {
		read = *bind.ProcessStart
	}
	lowerAt := read.Add(-margin)
	generation := 0
	for _, d := range ev.Deliveries {
		if d.Stream == bus.Stream && d.Consumer == consumer && !d.Reply.Taken.After(r.At) && len(d.Generations) == 1 {
			generation = d.Generations[0]
		}
	}
	var lower, upper uint64
	for _, d := range ev.Deliveries {
		if d.Stream != bus.Stream || d.Consumer != consumer || !slices.Contains(d.Generations, generation) || d.Reply.Taken.After(r.At) {
			continue
		}
		upper++
		if len(d.Generations) == 1 && d.Reply.Taken.Before(lowerAt) {
			lower++
		}
	}
	s.TapDeliveredBeforeRead, s.TapDeliveredByStart = new(lower), new(upper)
	if delivered := *r.ConsumerDelivered; delivered < lower || delivered > upper {
		return RowFail, fmt.Sprintf("relay %s carries %d delivered, and the tap saw %s deliver %d before %s and %d by the start", r.RelayID, delivered, consumer, lower,
			lowerAt.Format(time.RFC3339Nano), upper)
	}
	return RowPass, fmt.Sprintf("relay %s carries %d delivered, from the tap's %d to %d", r.RelayID, *r.ConsumerDelivered, lower, upper)
}

func init() {
	RegisterCountersClauseReader("events.bind-records", readBindRecords)
	RegisterCountersClauseReader("events.binding-rule", readBindingRule)
}

// bindingSection is the record's binding comparison, or the incomplete verdict of clause where it
// has none.
func bindingSection(rec *ComparisonRecord, clause string) (BindingComparison, *ClauseVerdict) {
	var c BindingComparison
	if !presentJSON(rec.Binding) {
		return c, &ClauseVerdict{ID: clause, Status: ClauseIncomplete, Detail: "the record holds no binding comparison: binding.go fills comparison.binding"}
	}
	if err := json.Unmarshal(rec.Binding, &c); err != nil {
		return c, &ClauseVerdict{ID: clause, Status: ClauseIncomplete, Detail: fmt.Sprintf("comparison.binding does not read: %v", err)}
	}
	return c, nil
}

// readBindRecords reads events.bind-records from comparison.binding.
func readBindRecords(rec *ComparisonRecord) ClauseVerdict {
	c, missing := bindingSection(rec, "events.bind-records")
	if missing != nil {
		return *missing
	}
	return bindRecordsVerdict(c)
}

// readBindingRule reads events.binding-rule from comparison.binding and the binding series' rows.
func readBindingRule(rec *ComparisonRecord) ClauseVerdict {
	c, missing := bindingSection(rec, "events.binding-rule")
	if missing != nil {
		return *missing
	}
	var rows []SeriesRow
	for _, row := range rec.Series {
		if row.Series == bindingSeries && row.Labels["kind"] == "binding" {
			rows = append(rows, row)
		}
	}
	return bindingRuleVerdict(c, rows)
}

// bindRecordsVerdict is events.bind-records judged again from the section: each bind record
// agrees with the checks its branch must meet, a same record follows an earlier bind of its
// process in the record's own binds, and each joined start's carried creation time equals the
// server's and its carried delivered count lies between the tap's two counts. A check with no
// verdict, or a start with nothing to compare, is incomplete.
func bindRecordsVerdict(c BindingComparison) ClauseVerdict {
	const clause = "events.bind-records"
	if len(c.Binds) == 0 {
		return ClauseVerdict{ID: clause, Status: ClauseIncomplete, Detail: "the binding comparison holds no bind record"}
	}
	var parts []ClauseVerdict
	part := func(verdict RowVerdict, format string, args ...any) {
		status, _ := rowStatus(verdict)
		parts = append(parts, ClauseVerdict{ID: clause, Status: status, Detail: fmt.Sprintf(format, args...)})
	}
	for i, b := range c.Binds {
		var rules []string
		switch b.Branch {
		case bindHolder:
			rules = []string{bindRuleHolderEvidence}
		case bindNone:
			rules = []string{bindRuleNoOtherHolder}
		case bindSame:
			verdict, detail := sameFollows(c.Binds, i)
			part(verdict, "bind %s: %s", b.BindID, detail)
			rules = []string{bindRuleNoOtherHolder}
		default:
			part(RowFail, "bind %s has the branch %q", b.BindID, b.Branch)
		}
		for _, rule := range rules {
			k := slices.IndexFunc(b.Checks, func(ch BindCheck) bool { return ch.Rule == rule })
			if k < 0 {
				part(RowIncomplete, "bind %s (%s) has no check of %s", b.BindID, b.Branch, rule)
				continue
			}
			part(b.Checks[k].Verdict, "bind %s (%s), %s: %s", b.BindID, b.Branch, rule, b.Checks[k].Detail)
		}
		for _, s := range b.Starts {
			switch {
			case s.ServerCreated == nil:
				part(RowIncomplete, "relay %s of bind %s: no server creation time to compare", s.RelayID, b.BindID)
			case !s.ConsumerCreated.Equal(*s.ServerCreated):
				part(RowFail, "relay %s of bind %s carries the creation time %s, the server's is %s", s.RelayID, b.BindID, s.ConsumerCreated.Format(time.RFC3339Nano), s.ServerCreated.Format(time.RFC3339Nano))
			}
			switch {
			case s.TapDeliveredBeforeRead == nil || s.TapDeliveredByStart == nil:
				part(RowIncomplete, "relay %s of bind %s: no delivery tap count to compare", s.RelayID, b.BindID)
			case s.ConsumerDelivered < *s.TapDeliveredBeforeRead || s.ConsumerDelivered > *s.TapDeliveredByStart:
				part(RowFail, "relay %s of bind %s carries %d delivered, outside the tap's %d to %d", s.RelayID, b.BindID, s.ConsumerDelivered, *s.TapDeliveredBeforeRead, *s.TapDeliveredByStart)
			}
		}
	}
	verdict := worstVerdict(clause, parts)
	if verdict.Status == ClausePass {
		verdict.Detail = fmt.Sprintf("each of the %d bind records and its joined starts agrees with the harness's reads", len(c.Binds))
	}
	verdict.Detail += fmt.Sprintf("; the delivery tap left %d deliveries between two generations of their consumer, and a start counts one that can be of its generation toward its upper bound alone", len(c.BetweenGenerations))
	return verdict
}

// bindingRuleVerdict is events.binding-rule judged again from the section: no start of a gain
// joins no bind, the section's count is R1's rule applied again to its binds and joined starts,
// and the binding series' rows, where given, hold that count as the harness's value. The rows'
// own comparison within 1% is their verdict, which the judge reads beside this.
func bindingRuleVerdict(c BindingComparison, rows []SeriesRow) ClauseVerdict {
	const clause = "events.binding-rule"
	var fails issueList
	for _, u := range c.UnjoinedStarts {
		fails.addf("relay %s of %s names the bind %s, which no bind record of its process holds", u.RelayID, u.SessionID, u.BindID)
	}
	count := 0
	for _, b := range c.Binds {
		for _, s := range b.Starts {
			if ruleCounts(b.Branch, b.ProcessStart, s.ConsumerCreated, s.ConsumerDelivered) {
				count++
			}
		}
	}
	if count != c.RuleCount {
		fails.addf("the section counts %d binding moves, and R1's rule over its bind records counts %d", c.RuleCount, count)
	}
	if len(rows) > 0 {
		harness, given := 0.0, false
		for _, row := range rows {
			if row.HarnessValue != nil {
				harness, given = harness+*row.HarnessValue, true
			}
		}
		if given && harness != float64(count) {
			fails.addf("the binding series' harness value is %g, not R1's count %d", harness, count)
		}
	}
	if len(fails) > 0 {
		return ClauseVerdict{ID: clause, Status: ClauseFail, Detail: joinIssues(fails)}
	}
	return ClauseVerdict{ID: clause, Status: ClausePass, Detail: fmt.Sprintf("R1's rule counts %d binding moves over %d bind records", count, len(c.Binds))}
}

// bindingCopy is the copy kind kind of h-v-events' never-relayed control. Each first requires the
// original's valid complete never-relayed population, read from its unchanged section, so no copy
// rescues a failed population; then it changes only the expected binding count (own-moves) or the
// parsed bind records and R1's count (branch-none, zero-delivered, added-same), never the
// population's evidence, and sets the copy's own expected failures, expanded through clauses.go.
func bindingCopy(kind string) CopyTransformFunc {
	return func(rec *EndRecord) (*EndRecord, error) {
		comp, err := ParseComparison(rec.Comparison)
		if err != nil {
			return nil, fmt.Errorf("the copy %s needs the original's never-relayed population: %w", kind, err)
		}
		if pop := readNeverRelayed(comp); pop.Status != ClausePass {
			return nil, fmt.Errorf("the copy %s needs the original's valid complete never-relayed population, and events.unrelayed-population reads %s: %s", kind, pop.Status, pop.Detail)
		}
		c, missing := bindingSection(comp, "events.binding-rule")
		if missing != nil {
			return nil, fmt.Errorf("the copy %s: %s", kind, missing.Detail)
		}
		var nr NeverRelayed
		if err := json.Unmarshal(comp.NeverRelayed, &nr); err != nil {
			return nil, fmt.Errorf("the copy %s: %w", kind, err)
		}
		leaves, err := changeBinding(kind, &c, comp, nr.PlantedIDs)
		if err != nil {
			return nil, fmt.Errorf("the copy %s: %w", kind, err)
		}
		expected, err := ExpandExpectedFailures("h-v-events", leaves)
		if err != nil {
			return nil, fmt.Errorf("the copy %s: %w", kind, err)
		}
		if comp.Binding, err = json.Marshal(c); err != nil {
			return nil, fmt.Errorf("the copy %s: %w", kind, err)
		}
		if rec.Comparison, err = comp.Extension(); err != nil {
			return nil, fmt.Errorf("the copy %s: %w", kind, err)
		}
		rec.Run.ExpectFail, rec.Run.MustPass = expected, false
		return rec, nil
	}
}

// changeBinding makes copy kind's change of c and of comp's binding series rows, and gives the
// clauses the copy must fail.
func changeBinding(kind string, c *BindingComparison, comp *ComparisonRecord, planted []string) ([]string, error) {
	restart := slices.IndexFunc(c.Binds, func(b BindRecordCheck) bool {
		return b.Branch == bindHolder && slices.ContainsFunc(b.Starts, func(s BindStart) bool { return slices.Contains(planted, s.SessionID) })
	})
	switch kind {
	case CopyOwnMoves:
		return []string{"events.binding-rule"}, setBindingHarness(comp, float64(c.TrueMoves))
	case CopyBranchNone:
		if restart < 0 {
			return nil, errors.New("no holder bind record's gain started a planted session")
		}
		b := &c.Binds[restart]
		leaves := []string{"events.binding-rule"}
		if k := slices.IndexFunc(b.Checks, func(ch BindCheck) bool { return ch.Rule == bindRuleNoOtherHolder }); k >= 0 && b.Checks[k].Verdict == RowFail {
			leaves = append(leaves, "events.bind-records")
		}
		b.Branch = bindNone
		c.RuleCount = 0
		for i := range c.Binds {
			for k, s := range c.Binds[i].Starts {
				counted := ruleCounts(c.Binds[i].Branch, c.Binds[i].ProcessStart, s.ConsumerCreated, s.ConsumerDelivered)
				c.Binds[i].Starts[k].CountedByRule = counted
				if counted {
					c.RuleCount++
				}
			}
		}
		return leaves, setBindingHarness(comp, float64(c.RuleCount))
	case CopyZeroDelivered:
		for i, b := range c.Binds {
			if deref(b.ReadAtSource) != readAtConsumerInfo {
				continue
			}
			for k, s := range b.Starts {
				if s.TapDeliveredBeforeRead != nil && *s.TapDeliveredBeforeRead > 0 {
					c.Binds[i].Starts[k].ConsumerDelivered = 0
					return []string{"events.bind-records"}, nil
				}
			}
		}
		return nil, errors.New("no relay start of a bind judged from a consumer info answer has a consumer the tap saw deliver before the judging read less the margin")
	case CopyAddedSame:
		from := restart
		if from < 0 || !otherHolderThroughout(c.Binds[from]) {
			from = slices.IndexFunc(c.Binds, otherHolderThroughout)
		}
		if from < 0 {
			return nil, errors.New("no bind record's judgment lies between two reads that both show another process holding the binding")
		}
		b := c.Binds[from]
		added := BindRecordCheck{BindID: b.BindID + "-added-same", Process: b.Process, Branch: bindSame, DeliverSubject: b.DeliverSubject, ProcessStart: b.ProcessStart,
			ReadAt: b.ReadAt, ReadAtSource: b.ReadAtSource, Checks: []BindCheck{}, Starts: []BindStart{}, Line: b.Line}
		added.Line.Offset++
		for _, ch := range b.Checks {
			if ch.Rule == bindRuleNoOtherHolder {
				added.Checks = append(added.Checks, ch)
			}
		}
		c.Binds = slices.Insert(c.Binds, from+1, added)
		verdict, detail := sameFollows(c.Binds, from+1)
		c.Binds[from+1].Checks = append(c.Binds[from+1].Checks, BindCheck{Rule: bindRuleSameFollows, Verdict: verdict, Detail: detail})
		return []string{"events.bind-records"}, nil
	}
	return nil, fmt.Errorf("no copy kind %q of the bind records", kind)
}

// otherHolderThroughout is whether the reads around b's judgment both show one other process
// holding the binding throughout, by its check computed from those reads.
func otherHolderThroughout(b BindRecordCheck) bool {
	return slices.ContainsFunc(b.Checks, func(ch BindCheck) bool { return ch.Rule == bindRuleNoOtherHolder && ch.Verdict == RowFail })
}

// setBindingHarness sets the harness's value of the binding series rows of comp to value, on the
// first row and 0 on any other, and judges each row again. It refuses a record with no such row,
// where a copy of the expected count would change nothing.
func setBindingHarness(comp *ComparisonRecord, value float64) error {
	first := true
	for i, row := range comp.Series {
		if row.Series != bindingSeries || row.Labels["kind"] != "binding" {
			continue
		}
		v := 0.0
		if first {
			v, first = value, false
		}
		comp.Series[i].HarnessValue = new(v)
		verdict, reason := comp.Series[i].rejudge()
		comp.Series[i].Verdict, comp.Series[i].Reason = verdict, new(reason)
	}
	if first {
		return fmt.Errorf("the record holds no row of %s{kind=\"binding\"}", bindingSeries)
	}
	return nil
}
