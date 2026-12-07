package main

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// The tenfold schedule of spec R1 and c-tenfold-validity: 21,700 distinct live tokens, each
// validated once every 8 s, staggered, over two broker processes (2,712.5 a second); one 8 s
// warm-up cycle; then 64 steady seconds with two batch renewers of 10,850 tokens each calling
// every 4 s, then 64 more with one renewer holding all 21,700 and the other stopped; and one
// 50,000-position call.
const (
	tenfoldPopulation    = 21700
	tenfoldSteadySeconds = 64
	tenfoldRenewSeconds  = 4
	tenfoldCycle         = 8 * time.Second
	tenfoldBulkPositions = 50000
	// tenfoldValidation is each scheduled validation's deadline: the window ciphertoken gives one
	// introspection (introspectTimeout), from the validation's scheduled moment.
	tenfoldValidation = 5 * time.Second
	// tenfoldHoldBelow is how far below the earliest deadline its positions' previous answers
	// installed every fourth unaffected renewal's answer is held until, once the broker has
	// answered it, and never past that point; a call whose round trip alone has passed it is held
	// 0. A four-second renewer cannot promise continuity for an answer delayed past its previous
	// installed deadline (plan v21, tenfold), so the unaffected batch renewal's holds end below
	// it, and the deliberate late arrivals are the revocation samples' and the negative controls'.
	tenfoldHoldBelow = 2 * time.Second
	// tenfoldLag is the most a scheduled validation may be issued after its moment before the
	// offered schedule counts as not kept.
	tenfoldLag = time.Second
	// tenfoldArmAfter is how far into each steady phase the holds of its samples' next answers
	// are armed; tenfoldInFlight is how long an answer written before its sample's revocation
	// stays on its way after the revocation answered; and tenfoldStalled is how long after the
	// batch sample's revocation was sent its renewer's next call stays on its way.
	tenfoldArmAfter = 6 * time.Second
	tenfoldInFlight = 3 * time.Second
	tenfoldStalled  = 12 * time.Second
)

// tenfoldPhases are the steady phases: the normal configuration, two renewers with the broker's
// clock as it is, and the failover one, one renewer with the broker's clock a second ahead.
var tenfoldPhases = []string{"normal", "failover"}

func tenfoldRows() []string {
	rows := []string{"tenfold.population", "tenfold.warmup", "tenfold.capacity", "tenfold.bulk-50000", "tenfold.report"}
	for _, phase := range tenfoldPhases {
		for _, row := range []string{"scalar.offered", "scalar.completed", "batch.renewals", "no-capacity-429", "revocation.scalar", "revocation.batch"} {
			rows = append(rows, "tenfold."+phase+"."+row)
		}
	}
	return rows
}

// phaseStats is one phase's scalar demand: what was offered, issued when, how each ended, what
// each broker-unreachable answer's cause was, and each errRanOut validation's class (ranOut).
type phaseStats struct {
	name       string
	start, end time.Time
	offered    atomic.Int64
	succeeded  atomic.Int64
	late       atomic.Int64
	timeouts   atomic.Int64
	unready    atomic.Int64
	inactive   atomic.Int64
	other      atomic.Int64
	maxLag     atomic.Int64
	mu         sync.Mutex
	causes     map[string]int
	ranOuts    ranOutTally
}

// ranOutText is the words of ciphertoken's errRanOut (internal/ciphertoken/introspect.go), which
// the package does not export: Verify's refusal of an answer whose send plus valid_for is not
// after the holder's clock at admission.
const ranOutText = "its answer ran out before the caller was admitted"

// ranOutTally is one phase's errRanOut validations by class (phaseStats.ranOut): the age at the
// validation's start of each "cached answer at its deadline", the round trip of each "flight
// slower than its validity", and for each "other" its age and its flight's round trip where it
// has them.
type ranOutTally struct {
	cachedAges []time.Duration
	slowTrips  []time.Duration
	other      int
	otherAges  []time.Duration
	otherTrips []time.Duration
}

// ranOut classifies one errRanOut validation, from started to ended, by flights, the latest
// flights of its token the verifier's transport saw (transportMeasure). last is the latest one
// sent before the validation started, and its age the time from its send to the start. The class
// is "cached answer at its deadline" when no introspection of the token was sent during the
// validation and last's age is within 1 s of its valid_for; "flight slower than its validity"
// when one sent during it took at least its own valid_for from its send to its whole answer; and
// "other" for every other.
func (s *phaseStats) ranOut(flights []flight, started, ended time.Time) {
	var last, during, slow *flight
	for i := range flights {
		f := &flights[i]
		switch {
		case f.sent.Before(started):
			if last == nil || f.sent.After(last.sent) {
				last = f
			}
		case !f.sent.After(ended):
			if during == nil {
				during = f
			}
			if slow == nil && f.hasValid && f.written.Sub(f.sent) >= f.validFor {
				slow = f
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case during == nil && last != nil && last.hasValid && max(started.Sub(last.sent)-last.validFor, last.validFor-started.Sub(last.sent)) <= time.Second:
		s.ranOuts.cachedAges = append(s.ranOuts.cachedAges, started.Sub(last.sent))
	case slow != nil:
		s.ranOuts.slowTrips = append(s.ranOuts.slowTrips, slow.written.Sub(slow.sent))
	default:
		s.ranOuts.other++
		if last != nil {
			s.ranOuts.otherAges = append(s.ranOuts.otherAges, started.Sub(last.sent))
		}
		if during != nil {
			s.ranOuts.otherTrips = append(s.ranOuts.otherTrips, during.written.Sub(during.sent))
		}
	}
}

// ranOutReport is the phase's errRanOut classes in words and as detail.
func (s *phaseStats) ranOutReport() (string, map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.ranOuts
	words := fmt.Sprintf("cached answer at its deadline %d (age %s); flight slower than its validity %d (round trip %s); other %d (age %s; round trip %s)",
		len(t.cachedAges), spreadWords(t.cachedAges), len(t.slowTrips), spreadWords(t.slowTrips), t.other, spreadWords(t.otherAges), spreadWords(t.otherTrips))
	return words, map[string]any{
		"cached_answer_at_its_deadline":   map[string]any{"count": len(t.cachedAges), "age_seconds": spread(t.cachedAges)},
		"flight_slower_than_its_validity": map[string]any{"count": len(t.slowTrips), "round_trip_seconds": spread(t.slowTrips)},
		"other":                           map[string]any{"count": t.other, "age_seconds": spread(t.otherAges), "round_trip_seconds": spread(t.otherTrips)},
	}
}

// spread is the min, median, 99th percentile and max of ds in seconds, nil for none.
func spread(ds []time.Duration) map[string]float64 {
	if len(ds) == 0 {
		return nil
	}
	sorted := slices.Clone(ds)
	slices.Sort(sorted)
	at := func(q float64) float64 { return seconds(sorted[int(math.Ceil(q*float64(len(sorted))))-1]) }
	return map[string]float64{"min": seconds(sorted[0]), "median": at(0.5), "p99": at(0.99), "max": seconds(sorted[len(sorted)-1])}
}

// spreadWords is spread as min/median/p99/max in seconds, "none" for none.
func spreadWords(ds []time.Duration) string {
	s := spread(ds)
	if s == nil {
		return "none"
	}
	return fmt.Sprintf("min/median/p99/max %.3f/%.3f/%.3f/%.3f s", s["min"], s["median"], s["p99"], s["max"])
}

// addressText is an IPv4 address with its port, as a transport error names one: the port of a
// connection's own end differs from one connection to the next.
var addressText = regexp.MustCompile(`\b(\d{1,3}\.){3}\d{1,3}:\d+\b`)

// unreachable counts one validation answered ciphertoken.ErrBrokerUnreachable under its cause:
// the error's words after the sentinel's, the transport's error among them, with each address
// written <addr>, so causes that differ by a connection's port alone count as one.
func (s *phaseStats) unreachable(err error) {
	cause := err.Error()
	if _, after, found := strings.Cut(cause, ciphertoken.ErrBrokerUnreachable.Error()); found {
		cause = strings.TrimPrefix(after, ": ")
	}
	if cause == "" {
		cause = "no cause beyond the broker unreachable"
	}
	cause = addressText.ReplaceAllString(cause, "<addr>")
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.causes == nil {
		s.causes = map[string]int{}
	}
	s.causes[cause]++
}

// causeCount is one unreachable cause and how many validations it ended.
type causeCount struct {
	Cause string `json:"cause"`
	Count int    `json:"count"`
}

// topCauses is the n most frequent unreachable causes, most frequent first.
func (s *phaseStats) topCauses(n int) []causeCount {
	s.mu.Lock()
	defer s.mu.Unlock()
	counted := make([]causeCount, 0, len(s.causes))
	for cause, count := range s.causes {
		counted = append(counted, causeCount{Cause: cause, Count: count})
	}
	slices.SortFunc(counted, func(a, b causeCount) int {
		if a.Count != b.Count {
			return b.Count - a.Count
		}
		return strings.Compare(a.Cause, b.Cause)
	})
	return counted[:min(n, len(counted))]
}

// renewalCall is one batch call of a renewer: its phase, which renewer, whether its answer was
// held below its positions' earliest deadline (heldBelow), and how it ended.
type renewalCall struct {
	renewOutcome
	phase     int
	renewer   string
	heldBelow bool
}

// cpuSeconds is the user plus system CPU time of process pid, "self" for this one: fields 14
// and 15 of /proc/<pid>/stat, read past the command's closing parenthesis, in clock ticks of
// USER_HZ, which Linux fixes at 100 for /proc.
func cpuSeconds(pid string) (float64, error) {
	data, err := os.ReadFile("/proc/" + pid + "/stat")
	if err != nil {
		return 0, err
	}
	text := string(data)
	fields := strings.Fields(text[strings.LastIndexByte(text, ')')+1:])
	// fields[0] is field 3, the state, so utime (14) and stime (15) are fields[11] and [12].
	if len(fields) < 13 {
		return 0, fmt.Errorf("/proc/%s/stat has %d fields after the command", pid, len(fields))
	}
	utime, errU := strconv.ParseFloat(fields[11], 64)
	stime, errS := strconv.ParseFloat(fields[12], 64)
	if err := errors.Join(errU, errS); err != nil {
		return 0, err
	}
	return (utime + stime) / 100, nil
}

// readCPU is the CPU seconds of the probe and of each broker now, by name, with an error's words
// in place of a process that could not be read.
func (w *tenfoldWorld) readCPU() map[string]any {
	read := map[string]any{}
	pids := map[string]string{"probe": "self"}
	for role, pid := range w.pids {
		pids[role] = strconv.Itoa(pid)
		if pid == 0 {
			pids[role] = ""
		}
	}
	for name, pid := range pids {
		if pid == "" {
			read[name] = "brokers.json names no pid"
			continue
		}
		if cpu, err := cpuSeconds(pid); err == nil {
			read[name] = cpu
		} else {
			read[name] = err.Error()
		}
	}
	return read
}

// tenfoldWorld is tenfold mode's brokers, population, holders and tallies, and the CPU seconds
// of the probe and of each broker (pids, from brokers.json) at each phase's start and end.
type tenfoldWorld struct {
	o         options
	rep       *report
	a, b      *broker
	pids      map[string]int
	clockFile string
	apiToken  string
	key       *ecdsa.PrivateKey
	tokens    []string
	samples   []string
	session   string

	verifiers  [2]*ciphertoken.Verifier
	transports []*holderTransport
	stats      []*phaseStats
	cpu        map[string][2]map[string]any
	// unheldAt is, for each steady phase the run reached the end of, how many of the 21,700
	// tokens the edge's ledger held no live answer for at that end.
	unheldAt map[string]int
	// clockErr is the failure, if any, to set the broker's introspection clock 1 s ahead for the
	// failover phase, which the phase's rows that claim that clock carry into their verdict;
	// clockResetErr is the failure to set it back after the run.
	clockErr      error
	clockResetErr error

	mu    sync.Mutex
	calls []renewalCall
}

func runTenfold(ctx context.Context, rep *report, o options) error {
	iss, signInSecret, err := standUp(o.dir)
	if err != nil {
		return err
	}
	secretsFile, err := writeJSONFile(o.dir, "memory-secrets.json", map[string]any{"secrets": []storedSecret{}})
	if err != nil {
		return err
	}
	settings := append(commonSettings(iss, signInSecret, secretsFile),
		"BROKER_TRUSTED_PROXY_HEADER=X-Forwarded-For",
		"BROKER_ACCESS_TOKEN_SECONDS=3600",
		"BROKER_EXCHANGE_K8S_AUDIENCE="+exchangeAudience,
		"BROKER_EXCHANGE_ACCOUNTS="+adaPodAccount+"="+project+"="+ada,
		"BROKER_SERVICE_LOGINS="+registrarService+"="+registrarAccount,
		"BROKER_POD_REGISTRARS="+registrarAccount+"="+adaPodAccount,
	)
	stack, err := handshake(ctx, o, map[string][]string{"candidate-a": settings, "candidate-b": settings})
	if err != nil {
		return err
	}
	key, err := proof.NewKey()
	if err != nil {
		return err
	}
	w := &tenfoldWorld{o: o, rep: rep, a: newBroker(stack.Brokers["candidate-a"]), b: newBroker(stack.Brokers["candidate-b"]),
		pids:      map[string]int{"candidate-a": stack.Brokers["candidate-a"].PID, "candidate-b": stack.Brokers["candidate-b"].PID},
		clockFile: stack.ClockFile, apiToken: iss.mint(apiAccount, brokerAudience, ""), key: key, session: "revocation-tenfold-session",
		cpu: map[string][2]map[string]any{}, unheldAt: map[string]int{}}
	if err := setClockOffset(w.clockFile, "0s"); err != nil {
		return err
	}
	uid := newPodUID("ada-worker")
	if err := w.a.register(ctx, iss.mint(adaPodAccount, brokerAudience, uid), w.session, iss.mint(registrarAccount, brokerAudience, "")); err != nil {
		return err
	}
	registered, err := w.register(ctx, iss.mint(adaPodAccount, exchangeAudience, uid))
	distinct := map[string]bool{}
	for _, token := range append(append([]string{}, w.tokens...), w.samples...) {
		distinct[token] = true
	}
	if !rep.check("tenfold.population", err == nil && len(w.tokens) == tenfoldPopulation && len(distinct) == tenfoldPopulation+len(w.samples),
		"21,700 distinct unaffected tokens and the revocation samples are registered before the schedule starts",
		fmt.Sprintf("%d exchanges in %.1f s: %d unaffected tokens and %d samples, %d distinct %s",
			len(w.tokens)+len(w.samples), registered.Seconds(), len(w.tokens), len(w.samples), len(distinct), errText(err)),
		map[string]any{"population": len(w.tokens), "samples": len(w.samples)}) {
		return nil
	}
	return w.run(ctx)
}

// register exchanges the population and the samples at broker A, spreading the exchanges over
// source addresses (X-Forwarded-For) so the token endpoint's per-address bucket bounds none, and
// answers how long it took.
func (w *tenfoldWorld) register(ctx context.Context, subject string) (time.Duration, error) {
	const workers, perAddress = 48, 50
	total := tenfoldPopulation + 2*len(tenfoldPhases)
	minted := make([]string, total)
	started := time.Now()
	var next atomic.Int64
	var mu sync.Mutex
	var failed error
	stopped := func() bool {
		mu.Lock()
		defer mu.Unlock()
		return failed != nil
	}
	var done sync.WaitGroup
	for range workers {
		done.Add(1)
		go func() {
			defer done.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= total || stopped() || ctx.Err() != nil {
					return
				}
				j := i / perAddress
				from := "10." + strconv.Itoa(j>>16&255) + "." + strconv.Itoa(j>>8&255) + "." + strconv.Itoa(j&255)
				token, err := w.a.exchange(ctx, w.key, exchangeForm(subject, w.session), from)
				if err != nil {
					mu.Lock()
					if failed == nil {
						failed = fmt.Errorf("exchange %d of %d: %w", i+1, total, err)
					}
					mu.Unlock()
					return
				}
				minted[i] = token
			}
		}()
	}
	done.Wait()
	if failed != nil {
		return time.Since(started), failed
	}
	if err := ctx.Err(); err != nil {
		return time.Since(started), err
	}
	w.tokens, w.samples = minted[:tenfoldPopulation], minted[tenfoldPopulation:]
	return time.Since(started), nil
}

// sample is one phase's revocation sample: the token, its prober, and its revocation's anchors.
type sample struct {
	token          string
	probe          *prober
	transport      *holderTransport
	revokeSent     time.Time
	revokeAnswered time.Time
	revokeErr      error
	heldActive     bool
	heldWritten    bool
}

func (w *tenfoldWorld) run(ctx context.Context) error {
	isSample := map[[32]byte]bool{}
	for _, token := range w.samples {
		isSample[tokenKey(token)] = true
	}
	var steady atomic.Bool
	// Under the introspect-503 and introspect-timeout controls, every hundredth unaffected scalar
	// introspection after the warm-up is answered with the control's fault; no other run installs
	// it, so no other run pays its hash and count.
	var inject func(tokens []string) fault
	if controlFault := map[string]fault{controlIntrospect503: fault503, controlIntrospectHang: faultHang}[w.o.control]; controlFault != noFault {
		var injected atomic.Int64
		inject = func(tokens []string) fault {
			if !steady.Load() || len(tokens) != 1 || isSample[tokenKey(tokens[0])] || injected.Add(1)%100 != 0 {
				return noFault
			}
			return controlFault
		}
	}
	// Each process's scalar verifier introspects as Dispatch's and the listener's do, on a clone
	// of http.DefaultTransport (newProductionTransport). The batch renewers keep the wide
	// transport: no production consumer of the batch route exists in this tree to model.
	for i, b := range []*broker{w.a, w.b} {
		transport := newProductionTransport()
		transport.measure = newTransportMeasure()
		transport.inject = inject
		for _, token := range w.samples {
			transport.track(token)
		}
		v, err := newVerifier(b.base, w.apiToken, transport, tenfoldValidation)
		if err != nil {
			return err
		}
		w.verifiers[i] = v
		w.transports = append(w.transports, transport)
	}
	start := time.Now().Add(2 * time.Second)
	steadyLength := time.Duration(tenfoldSteadySeconds) * time.Second
	w.stats = []*phaseStats{{name: "warmup", start: start, end: start.Add(tenfoldCycle)}}
	for i, name := range tenfoldPhases {
		begins := start.Add(tenfoldCycle + time.Duration(i)*steadyLength)
		w.stats = append(w.stats, &phaseStats{name: name, start: begins, end: begins.Add(steadyLength)})
	}
	end := w.stats[len(w.stats)-1].end

	// The renewers of the edge: one ledger, so the failover's renewer keeps the deadlines the
	// stopped one installed.
	edge := newLedger()
	half := tenfoldPopulation / 2
	renewers := [2]*renewer{}
	for i, b := range []*broker{w.a, w.b} {
		transport := newHolderTransport()
		w.transports = append(w.transports, transport)
		tokens := w.tokens[:half]
		if i == 1 {
			tokens = w.tokens[half:]
		}
		renewers[i] = newRenewer(b.base, w.apiToken, transport, tokens, edge)
	}
	// The batch revocation samples' transports, one a phase, join w.transports here, before any
	// goroutine reads it, so the phases' status tallies cover every caller class.
	sampleTransports := make([]*holderTransport, len(tenfoldPhases))
	for p := range sampleTransports {
		sampleTransports[p] = newHolderTransport()
		sampleTransports[p].track(w.samples[2*p+1])
	}
	w.transports = append(w.transports, sampleTransports...)

	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	var running sync.WaitGroup
	statuses := map[string][2]map[int]int{}
	snapshot := func(name string, at int) {
		merged := map[int]int{}
		for _, transport := range w.transports {
			counted := transport.statuses()
			for status, n := range counted {
				merged[status] += n
			}
		}
		pair := statuses[name]
		pair[at] = merged
		statuses[name] = pair
	}

	// The open-loop scalar schedule: validation n of token n mod 21,700 at its own moment,
	// whatever earlier validations are doing.
	running.Add(1)
	go func() {
		defer running.Done()
		total := tenfoldPopulation * (1 + len(tenfoldPhases)*tenfoldSteadySeconds/int(tenfoldCycle/time.Second))
		for n := 0; n < total; {
			now := time.Now()
			for n < total {
				at := start.Add(time.Duration(int64(n) * int64(tenfoldCycle) / tenfoldPopulation))
				if at.After(now) {
					break
				}
				running.Add(1)
				go w.validate(runCtx, &running, n, at)
				n++
			}
			if n < total && !pause(runCtx, 200*time.Microsecond) {
				return
			}
		}
	}()

	// The renewers' open-loop schedule: every 4 s of each steady phase, both in the normal one and
	// the first, holding all 21,700, in the failover one. Every fourth call's answer is held until
	// tenfoldHoldBelow before the earliest deadline its positions' previous answers installed.
	renewEvery := time.Duration(tenfoldRenewSeconds) * time.Second
	for phase := 1; phase < len(w.stats); phase++ {
		for i := range tenfoldSteadySeconds / tenfoldRenewSeconds {
			at := w.stats[phase].start.Add(time.Duration(i) * renewEvery)
			active := []int{0, 1}
			if phase == 2 {
				active = []int{0}
			}
			for _, r := range active {
				running.Add(1)
				go func(phase, r, i int, at time.Time) {
					defer running.Done()
					if !pause(runCtx, time.Until(at)) {
						return
					}
					if phase == 2 && i == 0 && r == 0 {
						renewers[0].hold(w.tokens)
					}
					held := i%4 == 3
					holdBelow := time.Duration(0)
					if held {
						holdBelow = tenfoldHoldBelow
					}
					out := renewers[r].renew(runCtx, holdBelow)
					w.mu.Lock()
					w.calls = append(w.calls, renewalCall{renewOutcome: out, phase: phase, renewer: "renewer-" + strconv.Itoa(r+1), heldBelow: held})
					w.mu.Unlock()
				}(phase, r, i, at)
			}
		}
	}

	// Each steady phase's revocation samples, probed every 100 ms outside ordinary demand: a
	// scalar token through broker A's verifier, and a batch token through a renewer of its own.
	var sampleRows sync.WaitGroup
	samples := make([][2]*sample, len(tenfoldPhases))
	for p := range tenfoldPhases {
		sampleRows.Add(1)
		go func(p int) {
			defer sampleRows.Done()
			samples[p] = w.revokeSamples(runCtx, p, w.stats[p+1], sampleTransports[p])
		}(p)
	}

	// The 50,000-position call, a third of the way into the failover phase.
	var bulkStatus, bulkResults, bulkLive, bulkSession int
	var bulkTook time.Duration
	var bulkErr error
	running.Add(1)
	go func() {
		defer running.Done()
		if !pause(runCtx, time.Until(w.stats[2].start.Add(steadyLength/3))) {
			return
		}
		positions := make([]string, tenfoldBulkPositions)
		for i := range positions {
			positions[i] = w.tokens[i%tenfoldPopulation]
		}
		sent := time.Now()
		got, read, err := w.b.batch(runCtx, positions, w.apiToken)
		bulkTook, bulkStatus, bulkErr, bulkResults = time.Since(sent), got.status, err, len(read.Results)
		for _, item := range read.Results {
			if item.Answer != nil && item.Answer.Active {
				bulkLive++
				if item.Answer.Session == w.session {
					bulkSession++
				}
			}
		}
	}()

	// The phases' boundaries: the status tallies and the processes' CPU seconds at each, the
	// warm-up's end, and the broker's clock a second ahead for the failover phase.
	for i, phase := range w.stats {
		if !pause(runCtx, time.Until(phase.start)) {
			break
		}
		snapshot(phase.name, 0)
		startCPU := w.readCPU()
		if i == 1 {
			steady.Store(true)
		}
		if i == 2 {
			w.clockErr = setClockOffset(w.clockFile, "1s")
		}
		if !pause(runCtx, time.Until(phase.end)) {
			break
		}
		snapshot(phase.name, 1)
		if i > 0 {
			w.unheldAt[phase.name] = edge.unheld(w.tokens, phase.end)
		}
		w.cpu[phase.name] = [2]map[string]any{startCPU, w.readCPU()}
	}
	ended := edge.unheld(w.tokens, end)
	pause(runCtx, tenfoldValidation+time.Second)
	stop()
	running.Wait()
	sampleRows.Wait()
	// Read once every renewal call has ended and been recorded, so the run-wide total covers the
	// same calls the phases' rows attribute.
	lapses := edge.lapsed()
	w.clockResetErr = setClockOffset(w.clockFile, "0s")
	w.report(statuses, lapses, ended, samples, bulkStatus, bulkResults, bulkLive, bulkSession, bulkTook, bulkErr)
	return nil
}

// validate is scheduled validation n, due at at: Verify on token n mod 21,700 at the verifier of
// broker (n mod 21,700) mod 2, with a fresh proof, within the validation's deadline.
func (w *tenfoldWorld) validate(ctx context.Context, done *sync.WaitGroup, n int, at time.Time) {
	defer done.Done()
	issued := time.Now()
	phase := w.stats[0]
	for _, candidate := range w.stats {
		if !at.Before(candidate.start) && at.Before(candidate.end) {
			phase = candidate
		}
	}
	phase.offered.Add(1)
	// Concurrent validations raise the phase's largest lag by compare-and-swap, so a smaller lag
	// never overwrites a larger one.
	lag := int64(issued.Sub(at))
	for old := phase.maxLag.Load(); lag > old && !phase.maxLag.CompareAndSwap(old, lag); old = phase.maxLag.Load() {
	}
	k := n % tenfoldPopulation
	validateCtx, cancel := context.WithDeadline(ctx, at.Add(tenfoldValidation))
	defer cancel()
	_, err := verify(validateCtx, w.verifiers[k%2], w.key, w.tokens[k])
	finished := time.Now()
	switch {
	case ctx.Err() != nil:
		// The run ended; this validation is not counted against its phase.
		phase.offered.Add(-1)
	case err == nil && !finished.After(at.Add(tenfoldValidation)):
		phase.succeeded.Add(1)
	case err == nil:
		phase.late.Add(1)
	case errors.Is(err, context.DeadlineExceeded) || !finished.Before(at.Add(tenfoldValidation)):
		phase.timeouts.Add(1)
	case errors.Is(err, ciphertoken.ErrNotActive):
		phase.inactive.Add(1)
	case errUnreachable(err):
		phase.unready.Add(1)
		phase.unreachable(err)
		if strings.Contains(err.Error(), ranOutText) {
			phase.ranOut(w.transports[k%2].measure.flightsOf(w.tokens[k]), issued, finished)
		}
	default:
		phase.other.Add(1)
	}
}

// revokeSamples runs phase p's two samples, one after the other, each admitted first: the next
// answer about it held on its way, the sample revoked at the broker, and the held answer released
// tenfoldInFlight after the revocation answered. The batch sample's next call is held as well
// until tenfoldStalled after its revocation was sent, so only the deadline its held answer
// installed ends its admission, as in R7's test. The probes run until 13 s after the batch
// sample's revocation was sent.
func (w *tenfoldWorld) revokeSamples(ctx context.Context, p int, phase *phaseStats, batchTransport *holderTransport) [2]*sample {
	scalar := &sample{token: w.samples[2*p], transport: w.transports[0]}
	scalar.probe = verifierProbe(w.verifiers[0], w.key, scalar.token)
	sampleRenewer := newRenewer(w.b.base, w.apiToken, batchTransport, []string{w.samples[2*p+1]}, newLedger())
	batch := &sample{token: w.samples[2*p+1], transport: batchTransport}
	batch.probe = renewerProbe(sampleRenewer, batch.token)
	both := [2]*sample{scalar, batch}
	if !pause(ctx, time.Until(phase.start)) {
		return both
	}
	probeCtx, stop := context.WithCancel(ctx)
	defer stop()
	var running sync.WaitGroup
	running.Add(3)
	go scalar.probe.run(probeCtx, &running)
	go batch.probe.run(probeCtx, &running)
	go func() {
		defer running.Done()
		ticker := time.NewTicker(time.Duration(tenfoldRenewSeconds) * time.Second)
		defer ticker.Stop()
		for {
			_ = sampleRenewer.renew(probeCtx, 0)
			select {
			case <-probeCtx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	if !pause(ctx, time.Until(phase.start.Add(tenfoldArmAfter))) {
		return both
	}
	// revokeHeld arms a hold of s's next answer, waits for the broker to have written it, revokes
	// s, and answers the hold, which the caller releases.
	revokeHeld := func(s *sample, match func([]string) bool) *held {
		armed := s.transport.hold(match)
		select {
		case written := <-armed.written:
			s.heldWritten, s.heldActive = true, written.active
		case <-time.After(20 * time.Second):
			return armed
		case <-ctx.Done():
			return armed
		}
		s.revokeSent = time.Now()
		s.revokeErr = w.a.revoke(ctx, s.token, oauthwire.ExchangeClientID, w.apiToken)
		s.revokeAnswered = time.Now()
		return armed
	}
	armed := revokeHeld(scalar, introspectionOf(scalar.token))
	pause(ctx, time.Until(scalar.revokeAnswered.Add(tenfoldInFlight)))
	close(armed.release)
	armed = revokeHeld(batch, anyCall)
	stalled := batchTransport.hold(anyCall)
	pause(ctx, time.Until(batch.revokeAnswered.Add(tenfoldInFlight)))
	close(armed.release)
	pause(ctx, time.Until(batch.revokeSent.Add(tenfoldStalled)))
	close(stalled.release)
	pause(ctx, time.Until(batch.revokeSent.Add(revocationBound+3*time.Second)))
	stop()
	running.Wait()
	return both
}

// report writes every row from the run's tallies. lapses is the edge ledger's count over the whole
// run and ended its tokens held by no live answer at the run's end; each phase's renewals row
// judges its own share instead, and tenfold.report's detail carries both.
func (w *tenfoldWorld) report(statuses map[string][2]map[int]int, lapses, ended int, samples [][2]*sample,
	bulkStatus, bulkResults, bulkLive, bulkSession int, bulkTook time.Duration, bulkErr error) {
	steadyLength := time.Duration(tenfoldSteadySeconds) * time.Second
	scheduled := int64(tenfoldPopulation * tenfoldSteadySeconds / int(tenfoldCycle/time.Second))
	warm := w.stats[0]
	w.rep.check("tenfold.warmup", warm.offered.Load() == tenfoldPopulation,
		"one complete 8 s cycle of every token's validation runs before the steady phases",
		fmt.Sprintf("the warm-up offered %d validations, %d succeeded", warm.offered.Load(), warm.succeeded.Load()), nil)
	phaseRows := map[string]any{}
	// attributed is the lapses the phases' renewals rows counted, by their calls' send times.
	attributed := 0
	for p, name := range tenfoldPhases {
		stats := w.stats[p+1]
		offered, succeeded := stats.offered.Load(), stats.succeeded.Load()
		lag := time.Duration(stats.maxLag.Load())
		span := steadyLength.Seconds()
		w.rep.check("tenfold."+name+".scalar.offered", offered == scheduled && lag <= tenfoldLag,
			"the 64 steady seconds offer exactly 173,600 scalar validations, 2,712.5 a second, each issued within 1 s of its moment",
			fmt.Sprintf("%d offered (%.1f a second) over %s from %s, the latest issued %s after its moment",
				offered, float64(offered)/span, steadyLength, stats.start.UTC().Format(time.RFC3339), lag.Round(time.Millisecond)),
			map[string]any{"offered": offered, "offered_per_second": float64(offered) / span, "max_issue_lag_seconds": seconds(lag)})
		causes := stats.topCauses(3)
		named := make([]string, len(causes))
		for i, c := range causes {
			named[i] = fmt.Sprintf("%d: %s", c.Count, c.Cause)
		}
		ranOutWords, ranOutDetail := stats.ranOutReport()
		var processTrips []string
		tripDetail := map[string]any{}
		for i, role := range []string{"candidate-a", "candidate-b"} {
			trips := w.transports[i].measure.tripsBetween(stats.start, stats.end)
			processTrips = append(processTrips, fmt.Sprintf("%s %d introspections, %s", role, len(trips), spreadWords(trips)))
			tripDetail[role] = map[string]any{"introspections": len(trips), "round_trip_seconds": spread(trips)}
		}
		w.rep.check("tenfold."+name+".scalar.completed", succeeded == scheduled && succeeded == offered,
			"every scheduled unaffected validation is admitted within its 5 s deadline: 100% successful completion",
			fmt.Sprintf("%d of %d admitted in time (%.1f a second); late %d, timeouts %d, broker unreachable %d (most frequent causes: [%s]), not active %d, other %d; ran out: %s; introspection round trips in the phase: %s",
				succeeded, offered, float64(succeeded)/span, stats.late.Load(), stats.timeouts.Load(), stats.unready.Load(), strings.Join(named, "; "),
				stats.inactive.Load(), stats.other.Load(), ranOutWords, strings.Join(processTrips, "; ")),
			map[string]any{"succeeded": succeeded, "succeeded_per_second": float64(succeeded) / span, "timeouts": stats.timeouts.Load(),
				"unreachable": stats.unready.Load(), "unreachable_causes": causes, "not_active": stats.inactive.Load(), "late": stats.late.Load(),
				"ran_out": ranOutDetail, "introspection_round_trips": tripDetail})

		// The row judges its own phase. A lapse (a position that arrived at or after the deadline
		// its token's previous answer installed) belongs to the phase whose interval holds the
		// send of the renewal call it arrived in: the call that ended the lapse. The calls, their
		// positions, failures and holds are the calls scheduled in the phase; the tokens held by no
		// live answer are read from the edge's ledger at the phase's end. The run-wide total is in
		// tenfold.report's detail.
		w.mu.Lock()
		calls, positions, live, failures, heldCalls, heldZero, latePositions := 0, 0, 0, 0, 0, 0, 0
		var callTrips, lateness, heldMargins, unheldMargins []time.Duration
		var described []map[string]any
		for _, call := range w.calls {
			if call.late > 0 && !call.sent.IsZero() && !call.sent.Before(stats.start) && call.sent.Before(stats.end) {
				latePositions += call.late
				lateness = append(lateness, call.lateness)
			}
			if call.phase != p+1 {
				continue
			}
			calls++
			positions += call.positions
			live += call.live
			if call.err != nil || call.status != http.StatusOK {
				failures++
			}
			if call.roundTrip > 0 {
				callTrips = append(callTrips, call.roundTrip)
			}
			// The arrival against the earliest deadline the call's positions' previous answers
			// installed: positive before it, negative at or after it.
			each := map[string]any{"renewer": call.renewer, "sent": call.sent.UTC().Format(time.RFC3339Nano),
				"round_trip_seconds": seconds(call.roundTrip), "held_below": call.heldBelow, "held_seconds": seconds(call.held),
				"positions": call.positions, "late_positions": call.late, "lateness_seconds": seconds(call.lateness), "error": errText(call.err)}
			if !call.deadline.IsZero() {
				each["deadline"] = call.deadline.UTC().Format(time.RFC3339Nano)
			}
			if !call.holdPoint.IsZero() {
				each["hold_point"] = call.holdPoint.UTC().Format(time.RFC3339Nano)
				each["hold_point_before_deadline_seconds"] = seconds(call.deadline.Sub(call.holdPoint))
				each["round_trip_passed_hold_point"] = call.holdPassed
			}
			if !call.deadline.IsZero() && !call.arrived.IsZero() {
				margin := call.deadline.Sub(call.arrived)
				each["arrived_before_deadline_seconds"] = seconds(margin)
				if call.heldBelow {
					heldMargins = append(heldMargins, margin)
				} else {
					unheldMargins = append(unheldMargins, margin)
				}
			}
			if call.heldBelow {
				heldCalls++
				if call.holdPassed {
					heldZero++
				}
			}
			described = append(described, each)
		}
		w.mu.Unlock()
		attributed += latePositions
		unheld, unheldRead := w.unheldAt[name]
		unheldWords := "the run did not reach the phase's end, so no count of tokens held by no live answer was read"
		var unheldDetail any
		if unheldRead {
			unheldWords = fmt.Sprintf("at the phase's end %d of the %d tokens were held by no live answer", unheld, tenfoldPopulation)
			unheldDetail = unheld
		}
		slices.SortFunc(described, func(a, b map[string]any) int { return strings.Compare(a["sent"].(string), b["sent"].(string)) })
		wantCalls := 2 * tenfoldSteadySeconds / tenfoldRenewSeconds
		if p == 1 {
			wantCalls = tenfoldSteadySeconds / tenfoldRenewSeconds
		}
		w.rep.check("tenfold."+name+".batch.renewals",
			calls == wantCalls && positions == 2*tenfoldPopulation*tenfoldSteadySeconds/int(tenfoldCycle/time.Second) && live == positions && failures == 0 &&
				latePositions == 0 && unheldRead && unheld == 0,
			"the renewers make every scheduled call (32 then 16, 347,200 positions each phase), every position live; no position of a renewal call sent in the phase arrives at or after the deadline its token's previous answer installed (each such lapse counts under the phase whose interval holds its call's send), and at the phase's end every one of the 21,700 tokens is held by a live answer; every fourth call's answer is held until 2 s below the earliest deadline its positions' previous answers installed and never past that point (held 0 where its round trip alone passed it)",
			fmt.Sprintf("%d calls, %d positions, %d live, %d failed; %d held until 2 s below their earliest deadline, %d of them held 0 because the round trip passed the hold point; round trips %s; arrival before the earliest deadline, held calls %s, others %s; %d calls sent in the phase arrived at or after their deadline at %d positions (the phase's lapses), the latest position of each %s past its deadline; %s",
				calls, positions, live, failures, heldCalls, heldZero, spreadWords(callTrips), spreadWords(heldMargins), spreadWords(unheldMargins),
				len(lateness), latePositions, spreadWords(lateness), unheldWords),
			map[string]any{"calls": calls, "positions": positions, "live": live, "held_calls": heldCalls, "held_zero_round_trip_passed": heldZero,
				"hold_below_seconds": seconds(tenfoldHoldBelow), "round_trip_seconds": spread(callTrips),
				"held_arrived_before_deadline_seconds": spread(heldMargins), "unheld_arrived_before_deadline_seconds": spread(unheldMargins),
				"late_calls": len(lateness), "lapses": latePositions, "lateness_seconds": spread(lateness), "unheld_at_phase_end": unheldDetail,
				"each_call": described})

		before, after := statuses[name][0], statuses[name][1]
		tooMany := after[http.StatusTooManyRequests] - before[http.StatusTooManyRequests]
		errors5xx := 0
		for status, n := range after {
			if status >= 500 {
				errors5xx += n - before[status]
			}
		}
		w.rep.check("tenfold."+name+".no-capacity-429", tooMany == 0 && errors5xx == 0,
			"no caller is answered a capacity 429 or a 5xx",
			fmt.Sprintf("%d answers 429 and %d answers 5xx across every caller class", tooMany, errors5xx),
			map[string]any{"429": tooMany, "5xx": errors5xx})

		for i, kind := range []string{"scalar", "batch"} {
			s := samples[p][i]
			id := "tenfold." + name + ".revocation." + kind
			if s == nil || s.revokeSent.IsZero() {
				w.rep.add(id, false, "the sample is revoked under load and last admitted at most 10 s after", "the sample was never revoked", nil)
				continue
			}
			last, found := s.probe.lastAdmission()
			took := last.decided.Sub(s.revokeSent)
			inFlight := false
			for _, d := range s.probe.decisions() {
				if d.admitted && d.decided.After(s.revokeAnswered) {
					inFlight = true
				}
			}
			late := outsideItsWindow(s.probe.decisions(), s.transport.flightsOf(s.token), windowSlack)
			clock, clockOK := "as it is", true
			if p == 1 {
				clock = "1 s ahead"
				if w.clockErr != nil {
					clock, clockOK = "not moved ahead: "+w.clockErr.Error(), false
				}
			}
			w.rep.check(id, s.revokeErr == nil && s.heldWritten && s.heldActive && found && took <= revocationBound && inFlight && len(late) == 0 && clockOK,
				"the "+kind+" sample, probed every 100 ms beside the load, is last admitted at most 10 s after its revocation was sent, an answer written before the commit kept on its way 3 s past it, and no admission comes at or after its answer's send plus valid_for",
				fmt.Sprintf("revocation sent %s, answered %.3f s later (%s); last admission %.3f s after the send; the held answer was live %t and admitted after the commit %t; admissions past their answer's send plus valid_for: %d; the broker's clock %s",
					s.revokeSent.UTC().Format(time.RFC3339Nano), s.revokeAnswered.Sub(s.revokeSent).Seconds(), errText(s.revokeErr), took.Seconds(), s.heldActive, inFlight, len(late), clock),
				map[string]any{"revoke_sent": s.revokeSent.UTC().Format(time.RFC3339Nano), "revoke_answered": s.revokeAnswered.UTC().Format(time.RFC3339Nano),
					"last_acceptance_seconds": seconds(took), "late_admissions": len(late)})
		}
		phaseRows[name] = map[string]any{"start": stats.start.UTC().Format(time.RFC3339Nano), "end": stats.end.UTC().Format(time.RFC3339Nano),
			"offered": offered, "succeeded": succeeded, "renewal_lapses": latePositions, "unheld_at_end": unheldDetail}
	}
	w.rep.check("tenfold.bulk-50000",
		bulkErr == nil && bulkStatus == http.StatusOK && bulkResults == tenfoldBulkPositions && bulkLive == tenfoldBulkPositions && bulkSession == tenfoldBulkPositions,
		"one 50,000-position call answers every unaffected position live, for its own session",
		fmt.Sprintf("HTTP %d in %.1f s: %d results, %d live, %d naming the session %s", bulkStatus, bulkTook.Seconds(), bulkResults, bulkLive, bulkSession, errText(bulkErr)), nil)
	peaks := []int{w.verifiers[0].LivePeak(), w.verifiers[1].LivePeak()}
	w.rep.check("tenfold.capacity", ciphertoken.CacheCapacity >= 2*(peaks[0]+peaks[1]),
		"the verifier's cache capacity is at least twice the measured peak of distinct live tokens",
		fmt.Sprintf("capacity %d against live peaks %d and %d (%d together)", ciphertoken.CacheCapacity, peaks[0], peaks[1], peaks[0]+peaks[1]),
		map[string]any{"capacity": ciphertoken.CacheCapacity, "live_peaks": peaks})
	var verifierWords []string
	verifierDetail := map[string]any{}
	for i, role := range []string{"candidate-a", "candidate-b"} {
		trips, validFor, newConns, reused := w.transports[i].measure.summary()
		verifierWords = append(verifierWords, fmt.Sprintf("%s: %d introspections, round trip %s, valid_for %v, %d on new connections and %d on reused ones",
			role, len(trips), spreadWords(trips), validFor, newConns, reused))
		verifierDetail[role] = map[string]any{"introspections": len(trips), "round_trip_seconds": spread(trips), "valid_for_seconds": validFor,
			"new_connections": newConns, "reused_connections": reused}
	}
	cpu := map[string]any{}
	var cpuWords []string
	for _, phase := range w.stats {
		readings, ok := w.cpu[phase.name]
		if !ok {
			continue
		}
		used := map[string]any{}
		for name, start := range readings[0] {
			began, beganOK := start.(float64)
			stopped, stoppedOK := readings[1][name].(float64)
			if beganOK && stoppedOK {
				used[name] = math.Round((stopped-began)*100) / 100
			}
		}
		cpu[phase.name] = map[string]any{"start": readings[0], "end": readings[1], "used": used}
		cpuWords = append(cpuWords, fmt.Sprintf("%s %v", phase.name, used))
	}
	w.rep.add("tenfold.report", true, "the run's identity, population, schedule, intervals, replicas, caller classes and rates",
		fmt.Sprintf("head %s, two broker processes on one database, %d tokens every %s, renewers every %ds, phases %v; scalar verifiers: %s; CPU seconds used in each phase: %s",
			shortCommit(w.o.head), tenfoldPopulation, tenfoldCycle, tenfoldRenewSeconds, tenfoldPhases, strings.Join(verifierWords, "; "), strings.Join(cpuWords, "; ")),
		map[string]any{"head": w.o.head, "control": w.o.control, "replicas": 2, "population": tenfoldPopulation, "cycle_seconds": tenfoldCycle.Seconds(),
			"scheduled_per_second": float64(tenfoldPopulation) / tenfoldCycle.Seconds(), "steady_seconds": tenfoldSteadySeconds, "renew_seconds": tenfoldRenewSeconds,
			"caller_classes": []string{"scalar verifier (two processes)", "batch renewer 1", "batch renewer 2", "50,000-position call", "scalar revocation sample", "batch revocation sample"},
			"phases":         phaseRows, "scalar_verifiers": verifierDetail, "cpu_seconds": cpu,
			"clock_offset": map[string]string{"failover_1s": errText(w.clockErr), "reset_0s": errText(w.clockResetErr)},
			"renewal_lapses": map[string]int{"run_wide": lapses, "sent_in_a_steady_phase": attributed, "sent_outside_every_steady_phase": lapses - attributed,
				"unheld_at_run_end": ended}})
}
