package envoyload

// owed_age.go is the comparison of the oldest owed age, envoy_session_delivery_owed_oldest_seconds
// by recipient_state (COUNTERS.md, "The oldest owed age"). It chooses the rule the build under
// test serves from the listener's served-series list at the build's commit, confirmed by the
// listener's metrics: the full gauge, whose list holds the read counter the build's docs name, or
// the framed gauge, whose list holds the gauge and not that counter; a build whose list cannot be
// read, or whose metrics disagree with it, is not compared. It holds each 10-second sample of each
// recipient state to that rule, against the maximum across the listener processes that have not
// ended, the edge listener's value left out: under the framed rule a range of the messages a
// running relay sent and has not seen completed, from the harness's own subscription on each
// session's deliver subject, which is each simulated session's own (side A's record of its
// arrivals), the acknowledgement tap and the stream reader's removals, each frame given its relay
// by the relay log records as receipts.go gives it; under the full rule the
// harness's oldest owed message, where the read counter and the read deadline the build's docs give
// show that the read the sample serves lies in a window in which that message did not change. It
// fills comparison.owed_age, gives compare.go the harness values of the gauge's rows, whose class
// owed-age it judges, and registers the reader of counters.owed-age, which needs h-v-counters'
// minimum evidence and, in the run of its control, a compared sample the control moved.

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"time"
)

// The rules a build's oldest-owed gauge is compared by (comparison-v1's owed_age.build.rule): the
// full gauge, the framed gauge of the delivery change, and none.
const (
	OwedRuleFull        = "full"
	OwedRuleFramed      = "framed"
	OwedRuleNotCompared = "not_compared"
)

// The verdicts of a sample (comparison-v1's owed_age.samples[].verdict): pass and fail of a
// compared sample, and a sample the rule does not compare.
const owedNotCompared = "not_compared"

const (
	// owedStateLabel is the gauge's label.
	owedStateLabel = "recipient_state"
	// owedReadResultLabel is the label of the full gauge's read counter, whose values are
	// owedReadComplete and owedReadIncomplete.
	owedReadResultLabel = "result"
	owedReadComplete    = "complete"
	owedReadIncomplete  = "incomplete"
	// owedTolerance is the 2 seconds each end of a sample's range is widened by.
	owedTolerance = timeGaugeTolerance
	// owedMinimum is the compared samples h-v-counters needs of each of live and unresponsive, each
	// with a nonzero expected age, and under the framed rule both ends of its range one message.
	owedMinimum = 5
	// owedAgeControl is h-v-counters' control that adds 30 seconds to the gauge on the path the
	// build's rule selects.
	owedAgeControl = "controls/h-v-counters-owed-age-plus-thirty.patch"
	// owedAgeClause is the clause the comparison decides.
	owedAgeClause = "counters.owed-age"
)

// owedStates are the recipient states the gauge serves a sample of, in the record's order.
var owedStates = []string{registryLive, registryUnresponsive}

// OwedAgeBuild is what the rule of a build's gauge is chosen from: the build's commit, the
// listener's served-series list at that commit (cmd/listener/testdata/served-series.txt), nil with
// why where it could not be read, and what the build's docs/architecture.md gives of the full
// gauge: the counter of the gauge's reads by result, "" where the docs name none, and the read's
// deadline (the longest a read runs before it counts incomplete), nil where they give none.
type OwedAgeBuild struct {
	Commit            string
	ServedSeries      []byte
	ServedSeriesError string
	ReadCounter       string
	ReadDeadline      *time.Duration
}

// OwedAgeRuleChoice is comparison-v1's owed_age.build: the build's commit, the rule its gauge is
// compared by, the series of its served-series list that chose the rule, the read counter and the
// read deadline its docs give, and why a build is not compared.
type OwedAgeRuleChoice struct {
	Commit         string   `json:"commit"`
	Rule           string   `json:"rule"`
	DecidingSeries *string  `json:"deciding_series"`
	ReadCounter    *string  `json:"read_counter"`
	ReadDeadlineS  *float64 `json:"read_deadline_s"`
	Reason         *string  `json:"reason"`
}

// ChooseOwedAgeRule chooses the rule of b's gauge from its served-series list, confirmed by
// metrics, the scrapes of its non-edge listeners: a list that holds the read counter the docs name
// serves the full gauge, which a scrape must serve too, since the counter appears after the first
// read; a list that holds the gauge and not that counter serves the framed gauge, which the scrapes
// serve with no read counter. A list that cannot be read, holds neither, or that the scrapes
// disagree with, or no scrape to confirm it, is not compared, and never by the framed rule; where
// the scrapes disagree, the choice keeps the series of the list they disagree with.
func ChooseOwedAgeRule(b OwedAgeBuild, metrics []ListenerScrape) OwedAgeRuleChoice {
	c := OwedAgeRuleChoice{Commit: b.Commit, Rule: OwedRuleNotCompared}
	if b.ReadCounter != "" {
		c.ReadCounter = new(b.ReadCounter)
	}
	if b.ReadDeadline != nil {
		c.ReadDeadlineS = new(b.ReadDeadline.Seconds())
	}
	refuse := func(format string, args ...any) OwedAgeRuleChoice {
		c.Rule, c.Reason = OwedRuleNotCompared, new(fmt.Sprintf(format, args...))
		return c
	}
	if b.ServedSeries == nil {
		return refuse("the served-series list of commit %s could not be read: %s", b.Commit, cmp.Or(b.ServedSeriesError, "no reason given"))
	}
	list, err := parseExposition(b.ServedSeries)
	if err != nil {
		return refuse("the served-series list of commit %s does not read: %v", b.Commit, err)
	}
	switch {
	case b.ReadCounter != "" && list.types[b.ReadCounter] == "counter":
		c.Rule, c.DecidingSeries = OwedRuleFull, new(b.ReadCounter)
	case list.types[owedOldestSeries] == "gauge":
		c.Rule, c.DecidingSeries = OwedRuleFramed, new(owedOldestSeries)
	default:
		return refuse("the served-series list of commit %s holds neither the gauge %s nor the read counter its docs name", b.Commit, owedOldestSeries)
	}
	if len(metrics) == 0 {
		return refuse("no scrape of a listener confirms the %s rule its served-series list chose", c.Rule)
	}
	servesGauge, servesCounter := false, false
	for _, m := range metrics {
		s := readOwedScrape(m, b.ReadCounter)
		if s.why != "" {
			return refuse("the %s rule cannot be confirmed: %s", c.Rule, s.why)
		}
		servesGauge = servesGauge || s.names[owedOldestSeries]
		servesCounter = servesCounter || b.ReadCounter != "" && s.names[b.ReadCounter]
	}
	switch {
	case c.Rule == OwedRuleFull && !servesCounter:
		return refuse("the served-series list of commit %s holds the read counter %s, and no scrape of a listener serves it", b.Commit, b.ReadCounter)
	case c.Rule == OwedRuleFramed && !servesGauge:
		return refuse("the served-series list of commit %s holds the gauge %s, and no scrape of a listener serves it", b.Commit, owedOldestSeries)
	case c.Rule == OwedRuleFramed && servesCounter:
		return refuse("the served-series list of commit %s does not hold the read counter %s, and a scrape of a listener serves it", b.Commit, b.ReadCounter)
	}
	return c
}

// OwedListener is one listener process generation of the run, by the driver's record: its
// instance, whether it is the edge listener, and when it started and ended, nil while it runs.
type OwedListener struct {
	InstanceID string
	Edge       bool
	StartedAt  time.Time
	EndedAt    *time.Time
}

// runsAt is whether the generation had started and not ended at t.
func (l OwedListener) runsAt(t time.Time) bool {
	return !t.Before(l.StartedAt) && (l.EndedAt == nil || t.Before(*l.EndedAt))
}

// OwedRound is one of the driver's 10-second scrape rounds: when it began, and each listener
// generation's scrape in it.
type OwedRound struct {
	At      time.Time
	Scrapes []ListenerScrape
}

// OwedFrame is one frame the harness's own subscription on a session's deliver subject took, which
// is the session's own (DriverRecord.Arrivals): the session; the frame's reply subject, where the
// session's transcript of the frame holds it, "" where none does (a frame to an absent session, one
// the admission filter rejected); the stream identity, stored sequence, stored time and delivery
// count its Envoy-Stream-Id, Envoy-Stream-Seq, Envoy-Stored-At and Envoy-Delivered headers carry;
// and when it arrived. A frame to an absent session is sent though the session reads nothing.
type OwedFrame struct {
	SessionID    string
	ReplySubject string
	StreamID     string
	StreamSeq    uint64
	StoredAt     time.Time
	Delivered    int
	At           time.Time
}

// OwedRemoval is one removal of a stored message from the stream that the harness's stream reader
// observed, and when.
type OwedRemoval struct {
	StreamID  string
	StreamSeq uint64
	At        time.Time
}

// OwedStateSpan is a session's state in the listener's registry, live, unresponsive or gone, from
// From until To, nil to the run's end, as the harness knows it. A moment no span of a session
// covers leaves its state unknown.
type OwedStateSpan struct {
	SessionID string
	State     string
	From      time.Time
	To        *time.Time
}

// OwedGap is a span in which the harness's subscription on the deliver subjects may have missed a
// frame: a gap of every session's subscription (Instance and Session ""), a gap of one session's
// own subscription, which the driver's close of its connection makes (Session names it), or a
// reconnect of a listener generation's connection (Instance names it), with its cause.
type OwedGap struct {
	Instance string
	Session  string
	From, To time.Time
	Cause    string
	// A loss can drop frames from a relay started before the subscription recovers; a registration
	// alone proves recovery only after a deliberate close and re-subscription.
	ConnectionLoss bool
}

// ranDuring is whether rel ran during g: it started by g's end and had not ended by g's start,
// at g's listener for a reconnect and of g's session for a gap of one session's subscription. Of
// such a gap, the relay a registration started from g's start on ran during none of it: the
// session registers only once its next connection subscribed its deliver subject.
func (g OwedGap) ranDuring(rel *relayState) bool {
	switch {
	case g.Instance != "" && rel.instance() != g.Instance:
		return false
	case g.Session != "" && (rel.view.SessionID != g.Session || !g.ConnectionLoss && rel.startRec.Cause == "registration" && !rel.start.Before(g.From)):
		return false
	}
	return !rel.start.After(g.To) && (!rel.ended || !rel.end.Before(g.From))
}

// where names the subscription or connection g is a gap of.
func (g OwedGap) where() string {
	switch {
	case g.Instance != "":
		return "the connection of " + g.Instance
	case g.Session != "":
		return "the subscription of " + g.Session + " on its deliver subject"
	}
	return "the harness's subscription on the deliver subjects"
}

// OwedInterval is one message the harness owes a session under the full gauge, sent or not: the
// session, the message's stream identity, stored sequence and stored time on the server's clock,
// and when it was owed, from its storing on the session's delivery path to its completion or its
// removal, To nil while it is still owed.
type OwedInterval struct {
	SessionID string
	StreamID  string
	StreamSeq uint64
	StoredAt  time.Time
	From      time.Time
	To        *time.Time
}

// OwedAgeInput is what the comparison reads: from the receipt comparison's input, the run's checks
// and controls, whether the build predates the delivery change, every listener's relay log records
// and the driver's record of its processes, the program map and the /connz reads that tell each
// reply inbox's process, the sessions' replies, and the acknowledgement tap's acknowledgements
// with the deliveries the listeners pulled; the build's served-series list and docs; each listener
// generation of the run; the driver's 10-second scrape rounds; the frames of the harness's
// subscription on the deliver subjects, its gaps, the sessions' own among them, and the listeners'
// reconnects; the stream reader's removals; each session's registry state; and, for the full
// gauge, the messages the harness owes each session.
type OwedAgeInput struct {
	Receipts  ReceiptsInput
	Build     OwedAgeBuild
	Listeners []OwedListener
	Rounds    []OwedRound
	Frames    []OwedFrame
	Gaps      []OwedGap
	Removals  []OwedRemoval
	States    []OwedStateSpan
	Owed      []OwedInterval
}

// OwedMessageRef is a message a sample's range end or expectation names (comparison-v1's
// owed_age message): its relay, null under the full rule, its session, stream identity, stored
// sequence and stored time.
type OwedMessageRef struct {
	RelayID   *string   `json:"relay_id"`
	SessionID string    `json:"session_id"`
	StreamID  string    `json:"stream_id"`
	StreamSeq uint64    `json:"stream_seq"`
	StoredAt  time.Time `json:"stored_at"`
}

// same is whether r and o name one message.
func (r *OwedMessageRef) same(o *OwedMessageRef) bool {
	return r != nil && o != nil && deref(r.RelayID) == deref(o.RelayID) && r.SessionID == o.SessionID && r.StreamID == o.StreamID && r.StreamSeq == o.StreamSeq
}

// OwedProcessValue is one listener generation's part in a sample: when it was scraped, nil for no
// scrape, the gauge's value it served, nil for none, whether it is the edge listener, and whether
// the sample's maximum takes it, which the edge listener's never is.
type OwedProcessValue struct {
	InstanceID string     `json:"instance_id"`
	At         *time.Time `json:"at"`
	Value      *float64   `json:"value"`
	Edge       bool       `json:"edge"`
	Counted    bool       `json:"counted"`
}

// OwedAgeSample is one sample of one recipient state (comparison-v1's owed_age.samples[]): when
// the round began, the state and the rule; the served maximum and each listener generation's part
// in it; the range's ends in seconds before their 2 seconds, with the message each end is, or the
// full gauge's expected message; whether the sample is compared, with its verdict and why.
type OwedAgeSample struct {
	At          time.Time          `json:"at"`
	State       string             `json:"state"`
	Rule        string             `json:"rule"`
	Served      *float64           `json:"served"`
	Processes   []OwedProcessValue `json:"processes"`
	Low         *float64           `json:"low_s"`
	High        *float64           `json:"high_s"`
	LowMessage  *OwedMessageRef    `json:"low_message"`
	HighMessage *OwedMessageRef    `json:"high_message"`
	Expected    *OwedMessageRef    `json:"expected_message"`
	Compared    bool               `json:"compared"`
	Verdict     string             `json:"verdict"`
	Reason      *string            `json:"reason"`
}

// judge is the sample's verdict from its values and why: not compared as the record says; for a
// compared sample incomplete where it lacks the served value or a range, or its range is upside
// down, else a pass where the served value lies in its range widened by 2 seconds at each end.
func (s OwedAgeSample) judge() (string, string) {
	switch {
	case !s.Compared:
		return owedNotCompared, deref(s.Reason)
	case s.Served == nil || s.Low == nil || s.High == nil:
		return string(RowIncomplete), "a compared sample with no served value or no range"
	case *s.Low > *s.High:
		return string(RowIncomplete), fmt.Sprintf("a range whose low end %v is above its high end %v", *s.Low, *s.High)
	case *s.Served < *s.Low-owedTolerance:
		return string(RowFail), fmt.Sprintf("%v is below the low end %v less 2 s", *s.Served, *s.Low)
	case *s.Served > *s.High+owedTolerance:
		return string(RowFail), fmt.Sprintf("%v is above the high end %v and 2 s", *s.Served, *s.High)
	}
	return string(RowPass), fmt.Sprintf("%v lies in [%v, %v], each end widened by 2 s", *s.Served, *s.Low, *s.High)
}

// qualifies is whether the sample counts toward h-v-counters' minimum: compared, with a nonzero
// expected age, which under the framed rule both ends of its range give as one message.
func (s OwedAgeSample) qualifies() bool {
	if !s.Compared || s.Low == nil || *s.Low <= 0 {
		return false
	}
	if s.Rule == OwedRuleFull {
		return s.Expected != nil
	}
	return s.LowMessage.same(s.HighMessage)
}

// moved is whether the control moved the sample: compared, with a message owed at its high end,
// and a served value above that end and its 2 seconds, older than any message the range holds.
func (s OwedAgeSample) moved() bool {
	if !s.Compared || s.Served == nil || s.High == nil || *s.High <= 0 {
		return false
	}
	return *s.Served > *s.High+owedTolerance
}

func (s OwedAgeSample) name() string {
	return fmt.Sprintf("the %s sample at %s", s.State, s.At.Format(time.RFC3339Nano))
}

// OwedAgeCount is the samples of one recipient state: compared, those of them that count toward
// h-v-counters' minimum, and not compared.
type OwedAgeCount struct {
	Compared    int `json:"compared"`
	Qualifying  int `json:"qualifying"`
	NotCompared int `json:"not_compared"`
}

// OwedAgeRecord is comparison.owed_age (comparison-v1's $defs.owed_age): the build's rule, the
// run's controls, each sample of each recipient state, and the samples' counts by state.
type OwedAgeRecord struct {
	Build    OwedAgeRuleChoice       `json:"build"`
	Controls []string                `json:"controls"`
	Samples  []OwedAgeSample         `json:"samples"`
	Counts   map[string]OwedAgeCount `json:"counts"`
}

// OwedAgeComparison is the comparison's record and its harness values of the gauge's rows.
type OwedAgeComparison struct {
	Record  *OwedAgeRecord
	Harness []HarnessValue
}

// Section is the comparison as comparison.owed_age.
func (c OwedAgeComparison) Section() (json.RawMessage, error) {
	if c.Record == nil {
		return jsonNull, nil
	}
	return json.Marshal(c.Record)
}

// owedScrape is what one listener scrape gives the comparison: when it was taken, the gauge's
// value of each recipient state, the read counter's of each result, every name it serves, and why
// it gives nothing.
type owedScrape struct {
	at    time.Time
	gauge map[string]float64
	reads map[string]float64
	names map[string]bool
	why   string
}

// readOwedScrape reads s, a scrape of a listener's /metrics, with readCounter the read counter's
// name, "" for none.
func readOwedScrape(s ListenerScrape, readCounter string) owedScrape {
	o := owedScrape{at: s.At, gauge: map[string]float64{}, reads: map[string]float64{}, names: map[string]bool{}}
	if s.Status != http.StatusOK {
		o.why = fmt.Sprintf("the scrape of %s at %s answered %d", s.Instance, s.At.Format(time.RFC3339Nano), s.Status)
		return o
	}
	exp, err := parseExposition([]byte(s.Body))
	if err != nil {
		o.why = fmt.Sprintf("the scrape of %s at %s does not read: %v", s.Instance, s.At.Format(time.RFC3339Nano), err)
		return o
	}
	for name := range exp.types {
		o.names[name] = true
	}
	for _, smp := range exp.samples {
		o.names[smp.name] = true
		switch {
		case smp.name == owedOldestSeries:
			o.gauge[smp.labels[owedStateLabel]] = smp.value
		case readCounter != "" && smp.name == readCounter:
			o.reads[smp.labels[owedReadResultLabel]] += smp.value
		}
	}
	return o
}

// owedRound is one scrape round as the comparison reads it: each listener generation running when
// it began, with its scrape, nil for none.
type owedRound struct {
	at      time.Time
	scrapes map[string]*owedScrape
}

// counted is the non-edge generations of the round, in instance order.
func (r owedRound) counted(listeners []OwedListener) []OwedListener {
	var out []OwedListener
	for _, l := range listeners {
		if !l.Edge && l.runsAt(r.at) {
			out = append(out, l)
		}
	}
	return out
}

// timeOf is when instance was scraped in the round, the round's start where it was not.
func (r owedRound) timeOf(instance string) time.Time {
	if s := r.scrapes[instance]; s != nil {
		return s.at
	}
	return r.at
}

// span is the earliest and latest scrape time of the counted generations of the round.
func (r owedRound) span(listeners []OwedListener) (time.Time, time.Time) {
	from, to := r.at, r.at
	for i, l := range r.counted(listeners) {
		t := r.timeOf(l.InstanceID)
		if i == 0 || t.Before(from) {
			from = t
		}
		if i == 0 || t.After(to) {
			to = t
		}
	}
	return from, to
}

// served is the round's sample of state before any rule: each listener generation's part, the
// maximum across the generations that have not ended, the edge listener's left out, and why there
// is none.
func (r owedRound) served(listeners []OwedListener, state string) ([]OwedProcessValue, *float64, string) {
	parts := []OwedProcessValue{}
	var largest *float64
	why := ""
	for _, l := range listeners {
		if !l.runsAt(r.at) {
			continue
		}
		p := OwedProcessValue{InstanceID: l.InstanceID, Edge: l.Edge, Counted: !l.Edge}
		s := r.scrapes[l.InstanceID]
		if s != nil {
			p.At = new(s.at)
			if v, ok := s.gauge[state]; ok && s.why == "" {
				p.Value = new(v)
			}
		}
		parts = append(parts, p)
		switch {
		case !p.Counted:
		case p.Value == nil && s == nil:
			why = cmp.Or(why, fmt.Sprintf("no scrape of %s, which had not ended", l.InstanceID))
		case p.Value == nil && s.why != "":
			why = cmp.Or(why, s.why)
		case p.Value == nil:
			why = cmp.Or(why, fmt.Sprintf("the scrape of %s at %s serves no value of %s", l.InstanceID, s.at.Format(time.RFC3339Nano), state))
		case largest == nil || *p.Value > *largest:
			largest = new(*p.Value)
		}
	}
	if why != "" {
		return parts, nil, why
	}
	if largest == nil {
		return parts, nil, "no listener generation that has not ended, the edge listener aside, ran in the round"
	}
	return parts, largest, ""
}

// owedStateBook is each session's registry states, by session.
type owedStateBook map[string][]OwedStateSpan

func newOwedStateBook(spans []OwedStateSpan) owedStateBook {
	book := owedStateBook{}
	for _, s := range spans {
		book[s.SessionID] = append(book[s.SessionID], s)
	}
	return book
}

// at is session's state at t, and whether the harness knows it.
func (b owedStateBook) at(session string, t time.Time) (string, bool) {
	for _, s := range b[session] {
		if !t.Before(s.From) && (s.To == nil || t.Before(*s.To)) {
			return s.State, true
		}
	}
	return "", false
}

// changedWithin is the first moment in (from, to] at which session's state, or whether the
// harness knows it, changed.
func (b owedStateBook) changedWithin(session string, from, to time.Time) (time.Time, bool) {
	var moments []time.Time
	for _, s := range b[session] {
		moments = append(moments, s.From)
		if s.To != nil {
			moments = append(moments, *s.To)
		}
	}
	slices.SortFunc(moments, time.Time.Compare)
	for _, m := range moments {
		if !m.After(from) || m.After(to) {
			continue
		}
		before, knownBefore := b.at(session, m.Add(-time.Nanosecond))
		after, knownAfter := b.at(session, m)
		if before != after || knownBefore != knownAfter {
			return m, true
		}
	}
	return time.Time{}, false
}

// framedStateOf is the state a session's messages count under in the framed gauge: live alone as
// live, any other state as unresponsive (cmd/listener's recipientStateOf).
func framedStateOf(state string) string {
	if state == registryLive {
		return registryLive
	}
	return registryUnresponsive
}

// owedKey is one sent message: its relay, session, stream identity and stored sequence.
type owedKey struct {
	relay, session, stream string
	seq                    uint64
}

// framedMessage is one message a relay sent, across every frame of it: its relay, stored time,
// first frame, and the first done on any of its frames and acknowledgement of it, nil for none.
type framedMessage struct {
	key      owedKey
	relay    *relayState
	storedAt time.Time
	sentAt   time.Time
	doneAt   *time.Time
	ackAt    *time.Time
}

func (m *framedMessage) ref() *OwedMessageRef {
	return &OwedMessageRef{RelayID: new(m.key.relay), SessionID: m.key.session, StreamID: m.key.stream, StreamSeq: m.key.seq, StoredAt: m.storedAt}
}

// owedDoubt is the first moment from which a session's sent messages are not known whole, and why.
type owedDoubt struct {
	at  time.Time
	why string
}

// streamSeq is one stored message of a stream.
type streamSeq struct {
	stream string
	seq    uint64
}

// framedBook is the framed rule's evidence: the relays, each message a relay sent, the first
// removal of each stored message, each session's doubt, and each relay that ran during a gap.
type framedBook struct {
	relays   relayIndex
	messages map[string][]*framedMessage
	removals map[streamSeq]time.Time
	doubts   map[string]owedDoubt
	gaps     []gapRelay
}

// gapRelay is a relay that ran during a gap (OwedGap.ranDuring), with the gap.
type gapRelay struct {
	gap   OwedGap
	relay *relayState
}

func (b *framedBook) doubt(session string, at time.Time, format string, args ...any) {
	if d, ok := b.doubts[session]; !ok || at.Before(d.at) {
		b.doubts[session] = owedDoubt{at: at, why: fmt.Sprintf(format, args...)}
	}
}

// acknowledgedKinds are the acknowledgements that take a message out of a relay's record: the
// relay takes the session's done, or settles a refusal, before it sends one of them.
var acknowledgedKinds = []AckKind{AckPositive, AckNext, AckTerminate}

// newFramedBook reads the framed rule's evidence from in: each frame of the harness's subscription
// given the relay live, at the frame's time, in the process whose connection subscribes its reply
// inbox, or, for a frame no transcript gives a reply subject, the one relay of its session live
// then at any listener; each done given the message whose frame's reply subject it answers; each
// acknowledgement given the relay live in the process that pulled the delivery it answers; and
// each relay that ran during a gap. A frame or a done the relays cannot place, or an
// acknowledgement the tap cannot join, leaves its session in doubt from its time on.
func newFramedBook(in OwedAgeInput) *framedBook {
	b := &framedBook{relays: buildRelays(in.Receipts.Records, in.Receipts.Processes), messages: map[string][]*framedMessage{},
		removals: map[streamSeq]time.Time{}, doubts: map[string]owedDoubt{}}
	bySession := map[string][]*relayState{}
	for _, rel := range b.relays.order {
		bySession[rel.view.SessionID] = append(bySession[rel.view.SessionID], rel)
	}
	for _, g := range in.Gaps {
		relays := b.relays.order
		if g.Session != "" {
			relays = bySession[g.Session]
		}
		for _, rel := range relays {
			if g.ranDuring(rel) {
				b.gaps = append(b.gaps, gapRelay{g, rel})
			}
		}
	}
	attributor := &replyAttributor{lifetimes: in.Receipts.Lifetimes, reads: in.Receipts.Connz, cache: map[string]attribution{}}
	frames := slices.Clone(in.Frames)
	slices.SortStableFunc(frames, func(a, c OwedFrame) int { return a.At.Compare(c.At) })
	byKey := map[owedKey]*framedMessage{}
	bySubject := map[string]*framedMessage{}
	for _, f := range frames {
		at := f.At.Format(time.RFC3339Nano)
		var rel *relayState
		if f.ReplySubject != "" {
			instance, err := attributor.instanceOf(f.SessionID, f.ReplySubject)
			if err != nil {
				b.doubt(f.SessionID, f.At, "the frame of %d at %s names a reply inbox no listener process is known to subscribe: %v", f.StreamSeq, at, err)
				continue
			}
			if rel = b.relays.relayAt(instance, f.SessionID, f.At); rel == nil {
				b.doubt(f.SessionID, f.At, "the frame of %d at %s from %s joins no relay of the session live there", f.StreamSeq, at, instance)
				continue
			}
		} else {
			var live []*relayState
			for _, r := range bySession[f.SessionID] {
				if r.liveAt(f.At) {
					live = append(live, r)
				}
			}
			if len(live) != 1 {
				b.doubt(f.SessionID, f.At, "the frame of %d at %s, which no transcript gives a reply subject, joins %d relays of the session live then", f.StreamSeq, at, len(live))
				continue
			}
			rel = live[0]
		}
		if f.StreamID == "" || f.StoredAt.IsZero() {
			b.doubt(f.SessionID, f.At, "the frame of %d at %s carries no stream identity or stored time", f.StreamSeq, at)
			continue
		}
		key := owedKey{relay: rel.id(), session: f.SessionID, stream: f.StreamID, seq: f.StreamSeq}
		m := byKey[key]
		if m == nil {
			m = &framedMessage{key: key, relay: rel, storedAt: f.StoredAt, sentAt: f.At}
			byKey[key] = m
			b.messages[rel.instance()] = append(b.messages[rel.instance()], m)
		}
		if f.ReplySubject != "" {
			bySubject[f.ReplySubject] = m
		}
	}
	for _, r := range in.Receipts.Replies {
		if r.Withheld || r.Word != "done" {
			continue
		}
		m := bySubject[r.ReplySubject]
		if m == nil {
			b.doubt(r.SessionID, r.At, "the done at %s answers %s, a frame the harness's subscription did not take", r.At.Format(time.RFC3339Nano), r.ReplySubject)
			continue
		}
		if m.doneAt == nil || r.At.Before(*m.doneAt) {
			m.doneAt = new(r.At)
		}
	}
	pulled := map[string]PulledDelivery{}
	for _, d := range in.Receipts.Deliveries {
		pulled[d.Reply.Reply] = d
	}
	for _, a := range in.Receipts.Acks {
		if !slices.Contains(acknowledgedKinds, a.Kind) {
			continue
		}
		d, ok := pulled[a.Subject]
		if !ok {
			b.doubt(a.SessionID, a.At, "the %s on %s joins no pulled delivery the tap saw", a.Kind, a.Subject)
			continue
		}
		rel := b.relays.relayAt(d.Listener.InstanceID, a.SessionID, d.Reply.Taken)
		if rel == nil {
			b.doubt(a.SessionID, a.At, "the %s on %s joins the delivery %s pulled when no relay of the session was live there", a.Kind, a.Subject, d.Listener.InstanceID)
			continue
		}
		for _, m := range b.messages[rel.instance()] {
			if m.relay == rel && m.key.seq == a.StreamSeq && (m.ackAt == nil || a.At.Before(*m.ackAt)) {
				m.ackAt = new(a.At)
			}
		}
	}
	for _, r := range in.Removals {
		k := streamSeq{r.StreamID, r.StreamSeq}
		if at, ok := b.removals[k]; !ok || r.At.Before(at) {
			b.removals[k] = r.At
		}
	}
	return b
}

// gapLeft is why no sample of round is compared: a relay that ran during a gap of the
// subscriptions, of its own session's subscription, or of its own listener's connection, and has
// not ended at its listener's scrape at or after the gap's start; "" for none. A scrape before the
// gap counts no frame the gap missed.
func (b *framedBook) gapLeft(round owedRound) string {
	for _, gr := range b.gaps {
		g, rel := gr.gap, gr.relay
		if t := round.timeOf(rel.instance()); t.Before(g.From) || !rel.liveAt(t) {
			continue
		}
		return fmt.Sprintf("relay %s of %s at %s ran during a gap of %s from %s to %s (%s) and has not ended, so a frame it sent may be missing",
			rel.id(), rel.view.SessionID, rel.instance(), g.where(), g.From.Format(time.RFC3339Nano), g.To.Format(time.RFC3339Nano), g.Cause)
	}
	return ""
}

// doubtLeft is why no sample of round is compared: a session in doubt by a listener's scrape that
// has a relay live then, or none in the records at all; "" for none.
func (b *framedBook) doubtLeft(round owedRound, listeners []OwedListener) string {
	for _, session := range slices.Sorted(maps.Keys(b.doubts)) {
		d := b.doubts[session]
		relayed := false
		for _, rel := range b.relays.order {
			if rel.view.SessionID != session {
				continue
			}
			relayed = true
			if t := round.timeOf(rel.instance()); !t.Before(d.at) && rel.liveAt(t) {
				return fmt.Sprintf("the messages %s's relay %s at %s sent are not known whole from %s: %s", session, rel.id(), rel.instance(), d.at.Format(time.RFC3339Nano), d.why)
			}
		}
		if from, _ := round.span(listeners); !relayed && !from.Before(d.at) {
			return fmt.Sprintf("the messages sent to %s are not known whole from %s, and no relay record of it names its relay: %s", session, d.at.Format(time.RFC3339Nano), d.why)
		}
	}
	return ""
}

// fill holds s, the framed sample of its state in round, to the range of the messages a running
// relay of each counted listener sent and has not seen completed, at that listener's scrape: the
// low end the oldest with no done for any of its frames, no removal and no acknowledgement, the
// high end the oldest with no acknowledgement; or says why s is not compared.
func (b *framedBook) fill(s *OwedAgeSample, round owedRound, listeners []OwedListener, states owedStateBook) {
	low, high := 0.0, 0.0
	var lowMsg, highMsg *framedMessage
	for _, l := range round.counted(listeners) {
		t := round.timeOf(l.InstanceID)
		for _, m := range b.messages[l.InstanceID] {
			if !m.relay.liveAt(t) || m.sentAt.After(t) || m.ackAt != nil && !m.ackAt.After(t) {
				continue
			}
			state, known := states.at(m.key.session, t)
			if !known {
				notCompared(s, "%s owes the message %d its relay %s sent, and its registry state at %s is unknown", m.key.session, m.key.seq, m.key.relay, t.Format(time.RFC3339Nano))
				return
			}
			if framedStateOf(state) != s.State {
				continue
			}
			age := t.Sub(m.storedAt).Seconds()
			if highMsg == nil || age > high {
				high, highMsg = age, m
			}
			removed, wasRemoved := b.removals[streamSeq{m.key.stream, m.key.seq}]
			if (m.doneAt == nil || m.doneAt.After(t)) && (!wasRemoved || removed.After(t)) && (lowMsg == nil || age > low) {
				low, lowMsg = age, m
			}
		}
	}
	s.Compared, s.Low, s.High = true, new(low), new(high)
	if lowMsg != nil {
		s.LowMessage = lowMsg.ref()
	}
	if highMsg != nil {
		s.HighMessage = highMsg.ref()
	}
}

// fullBook is the full rule's evidence: each message the harness owes, by session.
type fullBook struct {
	owed     []OwedInterval
	sessions map[string][]OwedInterval
}

func newFullBook(owed []OwedInterval) *fullBook {
	b := &fullBook{owed: owed, sessions: map[string][]OwedInterval{}}
	for _, o := range owed {
		b.sessions[o.SessionID] = append(b.sessions[o.SessionID], o)
	}
	return b
}

// owedAt is whether o is owed at t.
func (o OwedInterval) owedAt(t time.Time) bool {
	return !t.Before(o.From) && (o.To == nil || t.Before(*o.To))
}

func (o OwedInterval) ref() *OwedMessageRef {
	return &OwedMessageRef{SessionID: o.SessionID, StreamID: o.StreamID, StreamSeq: o.StreamSeq, StoredAt: o.StoredAt}
}

// oldestAt is the oldest message the harness owes a session of state at t, nil for none, and why
// it cannot tell: a session that owes a message at t and whose state then is unknown. A gone
// session adds nothing.
func (b *fullBook) oldestAt(t time.Time, state string, states owedStateBook) (*OwedInterval, string) {
	var oldest *OwedInterval
	for i, o := range b.owed {
		if !o.owedAt(t) {
			continue
		}
		got, known := states.at(o.SessionID, t)
		switch {
		case !known:
			return nil, fmt.Sprintf("%s owes the message %d and its registry state at %s is unknown", o.SessionID, o.StreamSeq, t.Format(time.RFC3339Nano))
		case got != state:
			continue
		}
		if oldest == nil || cmp.Or(o.StoredAt.Compare(oldest.StoredAt), cmp.Compare(o.StreamID, oldest.StreamID), cmp.Compare(o.StreamSeq, oldest.StreamSeq),
			cmp.Compare(o.SessionID, oldest.SessionID)) < 0 {
			oldest = &b.owed[i]
		}
	}
	return oldest, ""
}

// fill holds s, the full sample of its state in round, to the age of the harness's oldest owed
// message of the state at the round's scrapes, where the read the sample serves lies wholly in a
// window in which that message did not change: each counted listener counted at least one
// complete read and no incomplete read since the round before, so its read ended after that round
// and started after that round less the deadline d; and from then through this round the oldest
// owed message of the state was one message, and no session that owed a message changed its
// registry state. Else it says why s is not compared.
func (b *fullBook) fill(s *OwedAgeSample, prev *owedRound, round owedRound, listeners []OwedListener, states owedStateBook, d *time.Duration) {
	switch {
	case d == nil:
		notCompared(s, "the build's docs give no read deadline, so no sample of the full gauge is compared")
		return
	case prev == nil:
		notCompared(s, "no sample before it bounds when the read it serves started")
		return
	}
	for _, l := range round.counted(listeners) {
		s1, s0 := round.scrapes[l.InstanceID], prev.scrapes[l.InstanceID]
		if s0 == nil || s1 == nil || s0.why != "" || s1.why != "" {
			notCompared(s, "%s has no read counter in both this sample and the one before", l.InstanceID)
			return
		}
		c0, ok0 := s0.reads[owedReadComplete]
		c1, ok1 := s1.reads[owedReadComplete]
		i0, ok2 := s0.reads[owedReadIncomplete]
		i1, ok3 := s1.reads[owedReadIncomplete]
		switch {
		case !ok0 || !ok1 || !ok2 || !ok3:
			notCompared(s, "%s serves no read counter of each result in both this sample and the one before", l.InstanceID)
			return
		case c1 < c0 || i1 < i0:
			notCompared(s, "%s's read counter went back between the two samples", l.InstanceID)
			return
		case i1 > i0:
			notCompared(s, "%s counted %v incomplete reads since the sample before", l.InstanceID, i1-i0)
			return
		case c1 < c0+1:
			notCompared(s, "%s counted no complete read since the sample before", l.InstanceID)
			return
		}
	}
	prevFrom, _ := prev.span(listeners)
	from := prevFrom.Add(-*d)
	first, last := round.span(listeners)
	moments := []time.Time{from}
	for _, o := range b.owed {
		for _, m := range []*time.Time{&o.From, o.To} {
			if m != nil && m.After(from) && !m.After(last) {
				moments = append(moments, *m)
			}
		}
	}
	for _, session := range slices.Sorted(maps.Keys(b.sessions)) {
		owed := b.sessions[session]
		if !slices.ContainsFunc(owed, func(o OwedInterval) bool { return !o.From.After(last) && (o.To == nil || o.To.After(from)) }) {
			continue
		}
		if at, changed := states.changedWithin(session, from, last); changed {
			notCompared(s, "%s, which owed a message, changed its registry state at %s, inside the window from %s to %s", session, at.Format(time.RFC3339Nano),
				from.Format(time.RFC3339Nano), last.Format(time.RFC3339Nano))
			return
		}
	}
	moments = append(moments, last)
	var expected *OwedInterval
	for i, m := range moments {
		oldest, why := b.oldestAt(m, s.State, states)
		switch {
		case why != "":
			notCompared(s, "%s", why)
			return
		case i > 0 && !(expected == nil && oldest == nil) && !expected.refOrNil().same(oldest.refOrNil()):
			notCompared(s, "the oldest owed message of %s changed at %s, inside the window from %s to %s that the read the sample serves may span", s.State,
				m.Format(time.RFC3339Nano), from.Format(time.RFC3339Nano), last.Format(time.RFC3339Nano))
			return
		}
		expected = oldest
	}
	s.Compared, s.Low, s.High = true, new(0.0), new(0.0)
	if expected != nil {
		s.Expected = expected.ref()
		s.Low, s.High = new(first.Sub(expected.StoredAt).Seconds()), new(last.Sub(expected.StoredAt).Seconds())
	}
}

// refOrNil is the message o names, nil for none.
func (o *OwedInterval) refOrNil() *OwedMessageRef {
	if o == nil {
		return nil
	}
	return o.ref()
}

// notCompared leaves s not compared, for why.
func notCompared(s *OwedAgeSample, format string, args ...any) {
	s.Compared, s.Low, s.High, s.LowMessage, s.HighMessage, s.Expected = false, nil, nil, nil, nil, nil
	s.Verdict, s.Reason = owedNotCompared, new(fmt.Sprintf(format, args...))
}

// BuildOwedAge makes the comparison of in: the build's rule, chosen from its served-series list
// and its non-edge listeners' scrapes; each sample of each recipient state of each round held to
// it; and the harness values of the gauge's rows, which a build before the delivery change, which
// serves no gauge, has none of.
func BuildOwedAge(in OwedAgeInput) OwedAgeComparison {
	rounds := make([]owedRound, 0, len(in.Rounds))
	var metrics []ListenerScrape
	edge := map[string]bool{}
	for _, l := range in.Listeners {
		edge[l.InstanceID] = l.Edge
	}
	sorted := slices.Clone(in.Rounds)
	slices.SortStableFunc(sorted, func(a, b OwedRound) int { return a.At.Compare(b.At) })
	for _, r := range sorted {
		round := owedRound{at: r.At, scrapes: map[string]*owedScrape{}}
		for _, s := range r.Scrapes {
			read := readOwedScrape(s, in.Build.ReadCounter)
			round.scrapes[s.Instance] = &read
			if !edge[s.Instance] {
				metrics = append(metrics, s)
			}
		}
		rounds = append(rounds, round)
	}
	rec := &OwedAgeRecord{Build: ChooseOwedAgeRule(in.Build, metrics), Controls: nonNilSlice(slices.Clone(in.Receipts.Controls)), Samples: []OwedAgeSample{},
		Counts: map[string]OwedAgeCount{}}
	states := newOwedStateBook(in.States)
	var framed *framedBook
	var full *fullBook
	switch rec.Build.Rule {
	case OwedRuleFramed:
		framed = newFramedBook(in)
	case OwedRuleFull:
		full = newFullBook(in.Owed)
	}
	for i, round := range rounds {
		left := ""
		if framed != nil {
			left = cmp.Or(framed.gapLeft(round), framed.doubtLeft(round, in.Listeners))
		}
		for _, state := range owedStates {
			s := OwedAgeSample{At: round.at, State: state, Rule: rec.Build.Rule}
			var why string
			s.Processes, s.Served, why = round.served(in.Listeners, state)
			switch {
			case rec.Build.Rule == OwedRuleNotCompared:
				notCompared(&s, "%s", deref(rec.Build.Reason))
			case why != "":
				notCompared(&s, "%s", why)
			case left != "":
				notCompared(&s, "%s", left)
			case framed != nil:
				framed.fill(&s, round, in.Listeners, states)
			default:
				var prev *owedRound
				if i > 0 {
					prev = &rounds[i-1]
				}
				full.fill(&s, prev, round, in.Listeners, states, in.Build.ReadDeadline)
			}
			if s.Compared {
				s.Verdict, _ = s.judge()
			}
			c := rec.Counts[state]
			switch {
			case !s.Compared:
				c.NotCompared++
			case s.qualifies():
				c.Compared++
				c.Qualifying++
			default:
				c.Compared++
			}
			rec.Counts[state] = c
			rec.Samples = append(rec.Samples, s)
		}
	}
	for _, state := range owedStates {
		if _, ok := rec.Counts[state]; !ok {
			rec.Counts[state] = OwedAgeCount{}
		}
	}
	if in.Receipts.BeforeCounters {
		return OwedAgeComparison{Record: rec}
	}
	return OwedAgeComparison{Record: rec, Harness: owedHarnessValues(rec)}
}

// owedAgeRow is the evidence of one row of the gauge, which the class owed-age's rule reads: its
// recipient state, the samples of that state, and, in the run of the control, whether it moved a
// compared sample of any state.
type owedAgeRow struct {
	state   string
	samples []OwedAgeSample
	control bool
	moved   bool
}

// owedHarnessValues is the harness value of each row of the gauge: of live and of unresponsive the
// range of its deciding sample (owedDeciding), with every sample of the state; of other, which is
// no recipient state, 0.
func owedHarnessValues(rec *OwedAgeRecord) []HarnessValue {
	control, moved := slices.Contains(rec.Controls, owedAgeControl), slices.ContainsFunc(rec.Samples, OwedAgeSample.moved)
	var out []HarnessValue
	for _, state := range owedStates {
		samples := slices.DeleteFunc(slices.Clone(rec.Samples), func(s OwedAgeSample) bool { return s.State != state })
		h := HarnessValue{Program: cmdListener, Series: owedOldestSeries, Labels: map[string]string{owedStateLabel: state},
			Extension: owedAgeRow{state: state, samples: samples, control: control, moved: moved}}
		if i, verdict, why := owedDeciding(samples); i >= 0 && verdict != owedNotCompared {
			h.Lower, h.Upper = samples[i].Low, samples[i].High
		} else {
			h.Reason = why
		}
		out = append(out, h)
	}
	return append(out, HarnessValue{Program: cmdListener, Series: owedOldestSeries, Labels: map[string]string{owedStateLabel: "other"},
		Lower: new(0.0), Upper: new(0.0), Extension: owedAgeRow{state: "other", control: control, moved: moved}})
}

// owedDeciding is the sample a row's verdict rests on, its verdict and why: the first that fails,
// else the first compared one that is incomplete, else the last that passes; -1 where none is
// compared, with the first reason given.
func owedDeciding(samples []OwedAgeSample) (int, string, string) {
	incomplete, pass, compared := -1, -1, 0
	var incompleteWhy, passWhy string
	for i, s := range samples {
		switch verdict, why := s.judge(); verdict {
		case string(RowFail):
			return i, verdict, s.name() + ": " + why
		case string(RowIncomplete):
			if incomplete < 0 {
				incomplete, incompleteWhy = i, s.name()+": "+why
			}
		case string(RowPass):
			compared++
			pass, passWhy = i, s.name()+": "+why
		}
	}
	switch {
	case incomplete >= 0:
		return incomplete, string(RowIncomplete), incompleteWhy
	case pass >= 0:
		return pass, string(RowPass), fmt.Sprintf("each of the %d compared samples lies in its range; the last, %s", compared, passWhy)
	case len(samples) == 0:
		return -1, owedNotCompared, "the comparison took no sample of the state"
	}
	return -1, owedNotCompared, fmt.Sprintf("none of the %d samples is compared; %s: %s", len(samples), samples[0].name(), deref(samples[0].Reason))
}

// judgeOwedAgeRow is the rule of the class owed-age: a row of live or unresponsive passes where
// every compared sample of its state lies in its range widened by 2 seconds, and fails at the
// first that does not, comparing that sample's served maximum; with no compared sample it is
// incomplete, and so is every row in the run of the control where the control moved no compared
// sample. A row of other, no recipient state, holds the final scrape's value to 0 within 2 seconds.
func judgeOwedAgeRow(ev SeriesEvidence) Judgement {
	row, ok := ev.Extension.(owedAgeRow)
	if !ok {
		return Judgement{Verdict: RowIncomplete, Reason: "owed_age.go reads the row's samples, which its evidence lacks", ProgramValue: ev.Program}
	}
	if row.control && !row.moved {
		return Judgement{Verdict: RowIncomplete, Reason: "insufficient evidence: the control " + owedAgeControl + " moved no compared sample with a message owed", ProgramValue: ev.Program}
	}
	if !slices.Contains(owedStates, row.state) {
		j := JudgeSeries(SeriesEvidence{Class: ClassTimeGauge, Program: ev.Program, Harness: new(0.0)})
		return Judgement{Verdict: j.Verdict, Reason: row.state + " is no recipient state the harness owes a message in: " + j.Reason, ProgramValue: ev.Program}
	}
	i, verdict, why := owedDeciding(row.samples)
	if i < 0 {
		return Judgement{Verdict: RowIncomplete, Reason: why, ProgramValue: ev.Program}
	}
	return Judgement{Verdict: RowVerdict(verdict), Reason: why, ProgramValue: row.samples[i].Served}
}

// owedAgeOf is the record's comparison.owed_age, or why it has none to read.
func owedAgeOf(rec *ComparisonRecord) (*OwedAgeRecord, string) {
	if !presentJSON(rec.OwedAge) {
		return nil, "comparison.owed_age is null: owed_age.go recorded no comparison of the oldest owed age"
	}
	var r OwedAgeRecord
	if err := json.Unmarshal(rec.OwedAge, &r); err != nil {
		return nil, "comparison.owed_age, which owed_age.go writes, does not read: " + err.Error()
	}
	return &r, ""
}

// readOwedAge is counters.owed-age from comparison.owed_age, each sample judged again from its
// values: a compared sample outside its range fails; h-v-counters needs at least 5 compared
// samples of each of live and unresponsive with a nonzero expected age, which under the framed
// rule both ends of the range give as one message, and fails below it, zero against zero being no
// evidence. In the run of the control, a record whose control moved no compared sample with a
// message owed is incomplete, so the control fails as a control.
func readOwedAge(rec *ComparisonRecord) ClauseVerdict {
	if rec.BeforeCounters {
		return ClauseVerdict{Status: ClauseIncomplete, Detail: "a build before the delivery change serves no oldest-owed gauge, so no sample of it is compared"}
	}
	r, why := owedAgeOf(rec)
	if r == nil {
		return ClauseVerdict{Status: ClauseIncomplete, Detail: why}
	}
	var parts []ClauseVerdict
	qualifying := map[string]int{}
	moved := false
	for _, s := range r.Samples {
		verdict, why := s.judge()
		switch {
		case !slices.Contains(owedStates, s.State):
			parts = append(parts, ClauseVerdict{Status: ClauseFail, Detail: fmt.Sprintf("%s: %q is no recipient state of the gauge", s.name(), s.State)})
		case verdict == string(RowFail):
			parts = append(parts, ClauseVerdict{Status: ClauseFail, Detail: s.name() + " (" + s.Rule + "): " + why})
		case verdict == string(RowIncomplete):
			parts = append(parts, ClauseVerdict{Status: ClauseIncomplete, Detail: s.name() + ": " + why})
		}
		if s.qualifies() {
			qualifying[s.State]++
		}
		moved = moved || s.moved()
	}
	if slices.Contains(r.Controls, owedAgeControl) {
		if !moved {
			return ClauseVerdict{Status: ClauseIncomplete, Detail: fmt.Sprintf("insufficient evidence: the control %s moved no compared sample with a message owed (rule %s%s)",
				owedAgeControl, r.Build.Rule, reasonSuffix(r.Build.Reason))}
		}
		return worstVerdict("", append(parts, ClauseVerdict{Status: ClausePass, Detail: "the control moved a compared sample"}))
	}
	for _, state := range owedStates {
		if n := qualifying[state]; n < owedMinimum {
			parts = append(parts, ClauseVerdict{Status: ClauseFail, Detail: fmt.Sprintf("insufficient evidence: %d compared samples of %s with a nonzero expected age%s, below the %d h-v-counters needs (rule %s%s)",
				n, state, map[bool]string{true: "", false: ", both ends of the range one message"}[r.Build.Rule == OwedRuleFull], owedMinimum, r.Build.Rule, reasonSuffix(r.Build.Reason))})
		}
	}
	parts = append(parts, ClauseVerdict{Status: ClausePass, Detail: fmt.Sprintf("by the %s rule, %d samples of live and %d of unresponsive with a nonzero expected age, each in its range",
		r.Build.Rule, qualifying[registryLive], qualifying[registryUnresponsive])})
	return worstVerdict("", parts)
}

// reasonSuffix is why, as the end of a parenthesis, "" for none.
func reasonSuffix(why *string) string {
	if why == nil || *why == "" {
		return ""
	}
	return ": " + *why
}

func init() {
	RegisterEvidenceClassRule(ClassOwedAge, judgeOwedAgeRow)
	RegisterCountersClauseReader(owedAgeClause, readOwedAge)
}
