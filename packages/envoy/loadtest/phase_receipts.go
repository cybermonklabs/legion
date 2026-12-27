package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	phaseReceiptReceived = "received"
	phaseReceiptUnknown  = "unknown"
	phaseReceiptFailed   = "failed"
)

const (
	phaseProbeDialWait  = 2 * time.Second
	phaseRecordWait     = 30 * time.Second
	phaseRecordLimit    = 256 << 20
	phaseUnknownKept    = 8
	phasePublisherTail  = "publisher-tail"
	phaseEventsAnswered = 64
)

var phaseEvents atomic.Uint64

func phaseEvent() uint64 { return phaseEvents.Add(1) }

type phaseReceipt struct {
	Writer      string     `json:"writer"`
	Sequence    uint64     `json:"sequence"`
	Transport   string     `json:"transport"`
	SendStart   time.Time  `json:"send_start"`
	SendEnd     time.Time  `json:"send_end"`
	BeginEvent  uint64     `json:"begin_event"`
	EndEvent    uint64     `json:"end_event"`
	Outcome     string     `json:"outcome"`
	Process     string     `json:"process,omitempty"`
	ReceiptAt   *time.Time `json:"receipt_at,omitempty"`
	Error       string     `json:"error,omitempty"`
	Correlation string     `json:"correlation,omitempty"`
}

type phaseReceiptLedger struct {
	Domain   string         `json:"domain"`
	Attempts []phaseReceipt `json:"attempts"`
}

type phaseWriterRecord struct {
	PhaseReceipts *phaseReceiptLedger `json:"phase_receipts"`
	Attempts      int                 `json:"attempts"`
	LastSent      *time.Time          `json:"last_sent,omitempty"`
}

type phaseProbeSample struct {
	BeforeNS string `json:"before_ns"`
	AfterNS  string `json:"after_ns"`
	Events   uint64 `json:"events"`
	Error    string `json:"error,omitempty"`
}

type phaseProbeDomain struct {
	Source       string             `json:"source"`
	Samples      []phaseProbeSample `json:"samples"`
	EndedAfterNS string             `json:"ended_after_ns,omitempty"`
}

type phaseCoordinatorClock struct {
	Source    string `json:"source"`
	QuantumNS int64  `json:"quantum_ns"`
}

type phaseOldPod struct {
	Pod    string
	UID    string
	GoneAt time.Time
}

type phaseClockOrigin struct {
	Earliest time.Time `json:"earliest"`
	Latest   time.Time `json:"latest"`
	Unknown  []string  `json:"unknown,omitempty"`
}

type phasePodOrigins struct {
	Actual phaseClockOrigin `json:"actual"`
	Cutoff phaseClockOrigin `json:"cutoff"`
}

type phaseClockOrigins struct {
	Actual    phaseClockOrigin           `json:"actual"`
	Cutoff    phaseClockOrigin           `json:"cutoff"`
	ByUID     map[string]phasePodOrigins `json:"by_uid"`
	QuantumNS int64                      `json:"quantum_ns"`
}

func (o phaseClockOrigins) bounded() phaseClockOrigins {
	o.Actual.Unknown, o.Cutoff.Unknown = boundUnknown(o.Actual.Unknown), boundUnknown(o.Cutoff.Unknown)
	for uid, origins := range o.ByUID {
		origins.Actual.Unknown, origins.Cutoff.Unknown = boundUnknown(origins.Actual.Unknown), boundUnknown(origins.Cutoff.Unknown)
		o.ByUID[uid] = origins
	}
	return o
}

func boundUnknown(reasons []string) []string {
	if len(reasons) <= phaseUnknownKept {
		return reasons
	}
	return append(slices.Clone(reasons[:phaseUnknownKept]),
		fmt.Sprintf("%d more unresolved conditions; the step's receipt ledgers and probes hold each", len(reasons)-phaseUnknownKept))
}

func (l phaseReceiptLedger) tailClosed() bool {
	return slices.ContainsFunc(l.Attempts, func(a phaseReceipt) bool { return a.Correlation == phasePublisherTail && a.EndEvent != 0 })
}

type phaseBracket struct {
	lower, upper           time.Time
	lowerKnown, upperKnown bool
}

type phaseProbeClock struct {
	before, after []time.Time
	events        []uint64
	ended         time.Time
	endedKnown    bool
	quantum       time.Duration
	problem       string
}

func phaseEpochNS(text string) (time.Time, bool) {
	ns, err := strconv.ParseInt(text, 10, 64)
	return time.Unix(0, ns).UTC(), err == nil && ns > 0
}

func newPhaseProbeClock(d phaseProbeDomain, quantum time.Duration) phaseProbeClock {
	c := phaseProbeClock{quantum: quantum}
	if d.EndedAfterNS != "" {
		var ok bool
		if c.ended, ok = phaseEpochNS(d.EndedAfterNS); !ok {
			c.problem = fmt.Sprintf("ended_after_ns %q is not an epoch time", d.EndedAfterNS)
			return c
		}
		c.endedKnown = true
	}
	for i, sample := range d.Samples {
		if sample.Error != "" {
			continue
		}
		before, okBefore := phaseEpochNS(sample.BeforeNS)
		after, okAfter := phaseEpochNS(sample.AfterNS)
		switch {
		case !okBefore || !okAfter || after.Before(before):
			c.problem = fmt.Sprintf("probe sample %d has no readable before/after bracket", i)
			return c
		case len(c.events) > 0 && (before.Before(c.after[len(c.after)-1]) || sample.Events < c.events[len(c.events)-1]):
			c.problem = fmt.Sprintf("probe sample %d is not causally after the sample before it", i)
			return c
		}
		c.before, c.after, c.events = append(c.before, before), append(c.after, after), append(c.events, sample.Events)
	}
	return c
}

func (c phaseProbeClock) bracket(begin, end uint64) phaseBracket {
	var b phaseBracket
	if begin != 0 {
		for i, events := range c.events {
			if events >= begin {
				break
			}
			b.lower, b.lowerKnown = c.before[i], true
		}
	}
	if end != 0 {
		if i := slices.IndexFunc(c.events, func(events uint64) bool { return events >= end }); i >= 0 {
			b.upper, b.upperKnown = c.after[i].Add(c.quantum), true
		}
	}
	if c.endedKnown && (!b.upperKnown || c.ended.Add(c.quantum).Before(b.upper)) {
		b.upper, b.upperKnown = c.ended.Add(c.quantum), true
	}
	return b
}

type phaseAttempt struct {
	label string
	phaseBracket
	confirmed bool
	uid       string
}

func phaseStopClocks(cutoff time.Time, oldPods []phaseOldPod, clock phaseCoordinatorClock, probes map[string]phaseProbeDomain, ledgers []phaseReceiptLedger) phaseClockOrigins {
	out := phaseClockOrigins{QuantumNS: clock.QuantumNS, ByUID: make(map[string]phasePodOrigins, len(oldPods))}
	var problems []string
	invalidate := func(why string) { problems = append(problems, why) }
	if clock.Source == "" || clock.QuantumNS < 0 {
		invalidate("the coordinator clock that stamped the cutoff, the stops and the probes is not named")
	}
	quantum := time.Duration(max(clock.QuantumNS, 0))
	podsByName := map[string][]phaseOldPod{}
	uids := map[string]bool{}
	for _, pod := range oldPods {
		if pod.Pod == "" || pod.UID == "" || uids[pod.UID] {
			invalidate("the captured old pod inventory has an empty name, an empty UID or a repeated UID")
		}
		if pod.GoneAt.IsZero() {
			invalidate("old pod " + pod.Pod + " has no recorded stop evidence")
		}
		uids[pod.UID] = true
		podsByName[pod.Pod] = append(podsByName[pod.Pod], pod)
	}
	if len(oldPods) == 0 {
		invalidate("no old pod was captured")
	}
	if cutoff.IsZero() {
		invalidate("the common cutoff before the first scale is missing")
	}
	clocks := make(map[string]phaseProbeClock, len(probes))
	for name, domain := range probes {
		clocks[name] = newPhaseProbeClock(domain, quantum)
	}
	type identity struct {
		writer   string
		sequence uint64
	}
	seen := map[identity]bool{}
	var attempts []phaseAttempt
	for _, ledger := range ledgers {
		probe, probed := clocks[ledger.Domain]
		for _, attempt := range ledger.Attempts {
			key := identity{attempt.Writer, attempt.Sequence}
			if key.writer == "" || key.sequence == 0 || attempt.Transport == "" || seen[key] {
				invalidate(fmt.Sprintf("receipt writer %q sequence %d has a missing or repeated identity or transport", key.writer, key.sequence))
				continue
			}
			seen[key] = true
			if attempt.Outcome == phaseReceiptFailed {
				continue
			}
			label := fmt.Sprintf("%s sequence %d", attempt.Writer, attempt.Sequence)
			if attempt.BeginEvent == 0 || (attempt.EndEvent != 0 && attempt.EndEvent <= attempt.BeginEvent) {
				invalidate(label + " has missing or reversed send events")
				continue
			}
			var bound phaseOldPod
			if (attempt.Transport == "http" || attempt.Transport == "websocket") && attempt.Process != "" {
				switch matches := podsByName[attempt.Process]; len(matches) {
				case 0:
				case 1:
					bound = matches[0]
				default:
					invalidate(label + " names a process that more than one captured old pod holds")
					continue
				}
			}
			switch {
			case !probed:
				invalidate(label + " belongs to probe domain " + strconv.Quote(ledger.Domain) + ", which phase.json records no probe for")
				continue
			case probe.problem != "":
				invalidate(label + ": " + probe.problem)
				continue
			}
			br := probe.bracket(attempt.BeginEvent, attempt.EndEvent)
			if br.lowerKnown && br.upperKnown && br.upper.Before(br.lower) {
				invalidate(label + " has an upper bound before its lower bound")
				continue
			}
			confirmed := bound.UID != "" && attempt.Outcome == phaseReceiptReceived && attempt.ReceiptAt != nil && !attempt.ReceiptAt.IsZero()
			if bound.UID != "" && br.lowerKnown && br.lower.After(bound.GoneAt.Add(quantum)) {
				if confirmed {
					invalidate(label + " claims receipt by an old pod that was already found gone")
				}
				continue
			}
			attempts = append(attempts, phaseAttempt{label: label, phaseBracket: br, confirmed: confirmed, uid: bound.UID})
		}
	}
	out.Actual.Unknown, out.Cutoff.Unknown = slices.Clone(problems), slices.Clone(problems)
	for _, pod := range oldPods {
		candidates := phaseCandidates(attempts, pod.UID, pod.GoneAt, quantum)
		var origins phasePodOrigins
		origins.Actual.collect("old pod "+pod.UID, candidates)
		origins.Cutoff.collectAt("old pod "+pod.UID, cutoff, quantum, candidates)
		out.Actual.include(phaseAttempt{phaseBracket: phaseBracket{lower: origins.Actual.Earliest, upper: origins.Actual.Latest, lowerKnown: true}})
		out.Cutoff.include(phaseAttempt{phaseBracket: phaseBracket{lower: origins.Cutoff.Earliest, upper: origins.Cutoff.Latest, lowerKnown: true}})
		out.Actual.Unknown = append(out.Actual.Unknown, origins.Actual.Unknown...)
		out.Cutoff.Unknown = append(out.Cutoff.Unknown, origins.Cutoff.Unknown...)
		origins.Actual.Unknown = append(slices.Clone(problems), origins.Actual.Unknown...)
		origins.Cutoff.Unknown = append(slices.Clone(problems), origins.Cutoff.Unknown...)
		out.ByUID[pod.UID] = origins
	}
	return out
}

func phaseCandidates(attempts []phaseAttempt, uid string, gone time.Time, quantum time.Duration) []phaseAttempt {
	var out []phaseAttempt
	for _, a := range attempts {
		switch {
		case uid != "" && a.uid != "" && a.uid != uid:
		case a.uid == "" && !gone.IsZero() && a.lowerKnown && a.lower.After(gone.Add(quantum)):
		default:
			out = append(out, a)
		}
	}
	return out
}

func (origin *phaseClockOrigin) collect(scope string, attempts []phaseAttempt) {
	seen := false
	for _, a := range attempts {
		if !a.confirmed {
			continue
		}
		if !a.upperKnown {
			origin.Unknown = append(origin.Unknown, a.label+" has no probe snapshot after it, so its send time has no upper bound")
			continue
		}
		seen = true
		origin.include(a)
	}
	for _, a := range attempts {
		if !a.confirmed && (!a.upperKnown || origin.Earliest.IsZero() || !a.upper.Before(origin.Earliest)) {
			origin.Unknown = append(origin.Unknown, a.label+" is an unresolved send that is not strictly before the latest confirmed send")
		}
	}
	origin.finish(seen, "no confirmed send to "+scope)
}

func (origin *phaseClockOrigin) collectAt(scope string, cutoff time.Time, quantum time.Duration, attempts []phaseAttempt) {
	seen := false
	late := cutoff.Add(quantum)
	var straddle time.Time
	for _, a := range attempts {
		switch {
		case !a.confirmed:
		case a.upperKnown && !a.upper.After(cutoff):
			seen = true
			origin.include(a)
		case a.lowerKnown && a.lower.After(late):
		default:
			straddle = latestTime(straddle, a.until(late))
		}
	}
	origin.Latest = latestTime(origin.Latest, straddle)
	for _, a := range attempts {
		if a.confirmed || (a.lowerKnown && a.lower.After(late)) {
			continue
		}
		if origin.Earliest.IsZero() || !a.until(late).Before(origin.Earliest) {
			origin.Unknown = append(origin.Unknown, a.label+" is an unresolved send that is not strictly before the latest confirmed send at or before the cutoff")
		}
	}
	origin.finish(seen, "no confirmed send to "+scope+" certainly at or before the cutoff")
}

func (origin *phaseClockOrigin) include(a phaseAttempt) {
	if a.lowerKnown && a.lower.After(origin.Earliest) {
		origin.Earliest = a.lower
	}
	origin.Latest = latestTime(origin.Latest, a.upper)
}

func (origin *phaseClockOrigin) finish(seen bool, none string) {
	switch {
	case !seen:
		origin.Unknown = append(origin.Unknown, none)
	case origin.Earliest.IsZero():
		origin.Unknown = append(origin.Unknown, "no probe snapshot precedes the latest confirmed send, so its send time has no lower bound")
	}
}

func (a phaseAttempt) until(limit time.Time) time.Time {
	if !a.upperKnown || a.upper.After(limit) {
		return limit
	}
	return a.upper
}

func latestTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

type phaseReceiptCollector struct {
	domain    string
	mu        sync.Mutex
	sequences map[string]uint64
	attempts  []phaseReceipt
}

func newPhaseReceiptCollector(domain string) *phaseReceiptCollector {
	return &phaseReceiptCollector{domain: domain, sequences: map[string]uint64{}}
}

func (c *phaseReceiptCollector) begin(writer, transport, process, correlation string, at time.Time) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sequences[writer]++
	c.attempts = append(c.attempts, phaseReceipt{
		Writer: writer, Sequence: c.sequences[writer], Transport: transport, SendStart: at, BeginEvent: phaseEvent(),
		Process: process, Correlation: correlation, Outcome: phaseReceiptUnknown,
	})
	return uint64(len(c.attempts))
}

func (c *phaseReceiptCollector) finish(id uint64, at time.Time, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	attempt := &c.attempts[id-1]
	attempt.SendEnd, attempt.EndEvent = at, phaseEvent()
	if err != nil {
		attempt.Error = err.Error()
	}
}

func (c *phaseReceiptCollector) received(id uint64, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	attempt := &c.attempts[id-1]
	attempt.ReceiptAt = &at
	if attempt.Process != "" {
		attempt.Outcome = phaseReceiptReceived
	}
}

func (c *phaseReceiptCollector) observed(id uint64, process string, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	attempt := &c.attempts[id-1]
	attempt.ReceiptAt = &at
	if process != "" {
		attempt.Process = process
	}
}

func (c *phaseReceiptCollector) record(begin uint64, attempt phaseReceipt) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sequences[attempt.Writer]++
	attempt.Sequence, attempt.BeginEvent, attempt.EndEvent = c.sequences[attempt.Writer], begin, phaseEvent()
	c.attempts = append(c.attempts, attempt)
}

func (c *phaseReceiptCollector) snapshot() phaseReceiptLedger {
	c.mu.Lock()
	defer c.mu.Unlock()
	return phaseReceiptLedger{Domain: c.domain, Attempts: slices.Clone(c.attempts)}
}

func servePhaseProbe(ctx context.Context, path string) (stop func(), ready <-chan struct{}, err error) {
	for _, stale := range []string{path, path + ".final"} {
		if err := os.Remove(stale); err != nil && !os.IsNotExist(err) {
			return nil, nil, fmt.Errorf("remove the stale phase probe: %w", err)
		}
	}
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, nil, fmt.Errorf("serve the phase probe: %w", err)
	}
	readySignal, stopped := make(chan struct{}), make(chan struct{})
	var closing, opened sync.Once
	stop = func() {
		closing.Do(func() {
			final := strconv.FormatUint(phaseEvents.Load(), 10) + "\n"
			_ = os.WriteFile(path+".final", []byte(final), 0o600)
			_ = listener.Close()
			_ = os.Remove(path)
			close(stopped)
		})
	}
	go func() {
		select {
		case <-ctx.Done():
			_ = listener.Close()
		case <-stopped:
		}
	}()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			events := phaseEvents.Load()
			opened.Do(func() { close(readySignal) })
			_ = conn.SetWriteDeadline(time.Now().Add(phaseProbeDialWait))
			_, _ = fmt.Fprintf(conn, "%d\n", events)
			_ = conn.Close()
		}
	}()
	return stop, readySignal, nil
}

func phaseProbeRun(args []string) error {
	return phaseProbeAnswer(args, os.Stdin, os.Stdout)
}

func phaseProbeAnswer(args []string, in io.Reader, out io.Writer) error {
	fs := newCommandFlagSet("phase-probe", "(-socket <path> | -url <url>) [-record]",
		`Answers each line on stdin with one line, the count of phase events the loadgen process serving -socket
(-phase-probe) or -url holds at that moment, or "error <reason>" where it cannot be read. The coordinator stamps its own
clock before it writes the request line and after it reads the answer, and each pair brackets the one count. With
-record, it reads -url once, prints the writer's phase receipt record it answers, and refuses any other answer.`)
	socket := fs.String("socket", "", "the unix socket of the producer's -phase-probe")
	url := fs.String("url", "", "an http URL a producer answers with its count of phase events, or with -record its phase receipt record")
	record := fs.Bool("record", false, "with -url: print the writer's phase receipt record once")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case (*socket == "") == (*url == "") || fs.NArg() > 0:
		return fmt.Errorf("phase-probe takes one of -socket <path> and -url <url>, and no argument")
	case *record && *url == "":
		return fmt.Errorf("phase-probe -record reads the record of -url")
	case *record:
		return phaseRecordRead(*url, out)
	}
	read := func() string { return phaseProbeRead(*socket) }
	if *url != "" {
		read = func() string { return phaseProbeGet(*url) }
	}
	requests := bufio.NewScanner(in)
	for requests.Scan() {
		_, _ = fmt.Fprintln(out, read())
	}
	return requests.Err()
}

func phaseProbeRead(socket string) string {
	conn, err := net.DialTimeout("unix", socket, phaseProbeDialWait)
	if err != nil {
		if final, readErr := os.ReadFile(socket + ".final"); readErr == nil {
			text := strings.TrimSpace(string(final))
			if _, parseErr := strconv.ParseUint(text, 10, 64); parseErr == nil {
				return text
			}
		}
		return "error " + oneLine(err.Error())
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetReadDeadline(time.Now().Add(phaseProbeDialWait))
	line, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return "error " + oneLine(err.Error())
	}
	return strings.TrimSpace(line)
}

func phaseProbeGet(url string) string {
	client := http.Client{Timeout: phaseProbeDialWait}
	resp, err := client.Get(url)
	if err != nil {
		return "error " + oneLine(err.Error())
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, phaseEventsAnswered))
	if err != nil {
		return "error " + oneLine(err.Error())
	}
	text := strings.TrimSpace(string(body))
	if resp.StatusCode != http.StatusOK {
		return fmt.Sprintf("error answered %d: %s", resp.StatusCode, oneLine(text))
	}
	if _, err := strconv.ParseUint(text, 10, 64); err != nil {
		return "error " + oneLine("not a count of phase events: "+text)
	}
	return text
}

func phaseRecordRead(url string, out io.Writer) error {
	client := http.Client{Timeout: phaseRecordWait}
	resp, err := client.Get(url)
	if err != nil {
		return fmt.Errorf("read the phase receipt record at %s: %w", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, phaseRecordLimit+1))
	switch {
	case err != nil:
		return fmt.Errorf("read the phase receipt record at %s: %w", url, err)
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("%s answered %d, not a phase receipt record: %s", url, resp.StatusCode, oneLine(string(body[:min(len(body), 200)])))
	case len(body) > phaseRecordLimit:
		return fmt.Errorf("%s answered more than %d bytes, past the phase receipt record's bound", url, phaseRecordLimit)
	}
	var rec phaseWriterRecord
	if err := json.Unmarshal(body, &rec); err != nil {
		return fmt.Errorf("%s answered no phase receipt record: %w", url, err)
	}
	if rec.PhaseReceipts == nil || rec.PhaseReceipts.Domain == "" || rec.PhaseReceipts.Attempts == nil || rec.Attempts < 0 {
		return errors.New(url + " answered a record without a phase_receipts ledger of a named domain and its attempts")
	}
	_, err = out.Write(body)
	return err
}

func servePhaseEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "the phase event count is read with GET", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = fmt.Fprintf(w, "%d\n", phaseEvents.Load())
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
