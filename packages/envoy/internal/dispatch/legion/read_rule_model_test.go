package legion

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// read_rule_model_test.go is a seeded random test of the read rule of the Legion state intake.
// Each seed draws one sequence of steps over the kinds of input the rule's cases name, runs it on
// the package's intake rig with real NATS and real Postgres, keeps a model of each fake daemon's
// true state beside the rig, and checks four invariants of the rule as it goes and once the
// inputs stop.

// readRuleRow is one sequence the test runs: the seed its steps are drawn from, how many steps it
// draws, whether it draws the compound steps of a held starting read too (heldStarts,
// heldStartStep), from a second stream of the seed, and whether it draws the steps of the
// project's read source (sources, sourceStep), from a third, so a row that leaves either off draws
// the steps it drew before those steps were added. meets is each case of the read source the
// sequence must meet, which fails it where it misses one (checkSourceCases).
type readRuleRow struct {
	seed       uint64
	steps      int
	heldStarts bool
	sources    bool
	meets      sourceCase
}

// sourceCase is a set of the cases of the read source a sequence meets (checkSourceCases), one bit
// each: a seed meets them only by its draws, so a row names the ones its seed meets and the test
// holds the seed to them.
type sourceCase uint8

const (
	// snapshotRead is a good whole read that took its snapshot over the bus.
	snapshotRead sourceCase = 1 << iota
	// addressInPlace is a whole read no daemon accepted, which read the address in its place.
	addressInPlace
	// addressRetired is the retirement of an address a write typed (retiredLine).
	addressRetired
	// recordedDeleted is a delete of the setting while a snapshot recorded INFRA.
	recordedDeleted
	// recordedWritten is a write of the setting while a snapshot recorded INFRA.
	recordedWritten
)

// readRuleRows is what the test runs with no variable set. Six rows are seeds that failed at
// 7b1ad653, each cut to the fewest steps that still failed there and that pass with the rule as it
// stands (the skipped sequences, cursor.skips and skippedAbove, and a held read made by its holder
// of a dropped store, cursor.heldBy), and each fails invariant 2 there:
//   - seeds 7 (5 steps), 18 (7), 36 (24) and 29 (25): a read in flight that the cursor owed for gap
//     clears gap although events past the cap above its snapshot were skipped. At 7b1ad653 each
//     failed at its last step, a burst whose read a take-over brings back. With skippedAbove taken
//     out today, the first message past the cap of such a burst holds the read it owes (row 8.1),
//     so each fails at the end instead: "it owes no read, and no message or read of INFRA is
//     pending: nothing brings it up".
//   - seeds 12 (27 steps) and 5 (40): a held read orphaned when its holder is a message of a store
//     the cursor drops - seed 12's holder a boot of a marked store replayed after a take-over, seed
//     5's a message past the cap of the store a write left - so at the end "it names the message at
//     stream sequence N as the owed read's holder, and no message of INFRA is pending: that holder
//     never makes the read". Neither reaches that holder with the rule as it stands: no message of
//     a dropped store is judged while the cursor names it as the holder in either sequence, and
//     both pass with cursor.heldBy's guard taken out of finishesUnapplied, as they did at
//     a869784c. Whole reads of a project start ReadRetryAfter apart whatever their reasons
//     (read-rule-cases v11, after 7b1ad653), so in seed 5 the write before each burst whose first
//     message past the cap is of the store the write left (steps 21 and 32) finds its starting
//     read not due, and its wake defers it: no read is in flight as the burst's messages arrive,
//     none of them is past the cap, and none takes the hold. The defect is guarded by
//     TestEventsPastTheCapBehindAHeldMessageOfADroppedStoreAreAppliedWhenTheReadFindsAnotherStore,
//     whose holder of the store the setting named before makes no read once the guard is out.
//
// Seed 1030 (120 steps), the tester's round 19, failed invariant 2 at bc057cc2 and 60cd52d6: the
// setting's daemon is redeployed into the recorded old store and boots there (row 3.5), its next
// reads all fail until the boot that holds the read is released, and every later message of that
// daemon is of a store the cursor forgets, which then made no read while the cursor held a store,
// so the owed read was never made: "it owes a read that no message holds, and its last read failed
// or a holder was released, but 3 next messages of the daemon did not bring the cursor up". It
// passes with row 4.3 of read-rule-cases v9: such a message makes an owed, due and unheld read
// whatever store the cursor holds (callRead).
//
// Seeds 8 and 37 meet the rest: the read that stops answering until its holder is let go, six
// take-overs, a redeploy to the old store, a stall and four redeploys. Each end moves the intake's
// clock on to the end of the delay its steps left the owed read's holder handed back with, up to
// ReadRetryAfter more (runUntil), which the steps alone do not decide.
//
// Seed 1 (30 steps, heldStarts on) draws the held starting read's steps (heldStartStep): two held
// starting reads that end with a take-over (steps 11 and 15) and two that end with a third write of
// the same URL (steps 23 and 28). It passes with the rule that a write of the same URL keeps the
// hold reverted too, since a write that resets a cursor naming a holder records that holder as
// released (cursor.reset), so the hold's count never starts again. The rule itself is guarded by
// TestASettingWrittenWhileAMessageHoldsTheStartingReadKeepsTheFloorAboutElevenMinutes,
// TestAWriteOfTheSameURLKeepsTheHoldAndAWriteOfAnotherURLRecordsItsRelease and
// TestTwoFirstWritesOfOneURLTakeTurnsAndTheSecondKeepsTheHold, which each fail with it reverted.
//
// Every other row leaves heldStarts off, so each draws exactly the steps it drew before those steps
// were added: the six above and seed 1030 keep the steps of a recorded failure, and seeds 8 and 37
// draw 40, as many as readRuleDefaultSteps. Each seed that LEGION_READ_RULE_SEED or
// LEGION_READ_RULE_SEEDS names turns them on.
//
// Seeds 2 and 3 (40 steps each, sources on) draw the read source's steps (sourceStep): the
// project's daemon takes the release that answers the snapshot request or rolls back from it, each
// with a boot, and the setting is deleted. Both meet a read no daemon accepts that reads the
// address in its place, and seed 3 a good read of a snapshot, a delete of the setting while a
// snapshot records the project and a write of the setting then. Each row names the cases its seed
// meets (meets), and a seed that misses one fails. Whether a read takes the snapshot or the address
// turns on the steps, and not on how long its request waits: the accept bound runs on the rig's
// clock, which the rig moves past it only once no answer to the request can come
// (intakeRig.passDeclined), so an answer the model's daemon gives begins within it on any machine.
// Neither seed meets the retirement of an address a write typed, so no row names it;
// TestABusAnswerRetiresTheAddressAndKeepsTheCursor and TestABootOfAProjectWithATypedAddressReadsItOnce
// hold it. Every other row leaves sources off, and each seed a variable names turns them on.
var readRuleRows = []readRuleRow{
	{seed: 7, steps: 5}, {seed: 18, steps: 7}, {seed: 36, steps: 24}, {seed: 29, steps: 25},
	{seed: 12, steps: 27}, {seed: 5, steps: 40}, {seed: 8, steps: 40}, {seed: 37, steps: 40},
	{seed: 1030, steps: 120}, {seed: 1, steps: 30, heldStarts: true},
	{seed: 2, steps: 40, sources: true, meets: addressInPlace},
	{seed: 3, steps: 40, sources: true, meets: snapshotRead | addressInPlace | recordedDeleted | recordedWritten},
}

// readRuleDefaultSteps is how many steps a seed named by LEGION_READ_RULE_SEED or
// LEGION_READ_RULE_SEEDS draws, unless LEGION_READ_RULE_STEPS says otherwise.
const readRuleDefaultSteps = 40

// readRuleWindow is the rig's client window (windowed): a guard for a read that must not hang, and
// the end of a read a burst holds at its daemon while a take-over stops the intake; a burst lets its
// held answer go well within it. A stalled read ends at the stall (fakeDaemon.stalls).
// readRuleCatchUp is how long a sequence's end waits for the cursor to reach the setting's daemon
// once the intake's clock has moved past ReadRetryAfter, in real time and in the moves of the
// intake's clock runUntil makes: a message that holds the owed read goes back for ReadRetryAfter at
// the most, and comes back once the clock reaches the end of that delay (intakeRig.park).
// readRuleFloor is how long it then waits, in real time and in runUntil's moves of the clock, for the
// durable's ack floor to reach the last message, after a take-over where the floor is not reached
// within readRuleSettle of either: a message handed back with a delay before the inputs stopped comes
// back only once the clock reaches the end of that delay, up to ReadRetryAfter on, and a take-over
// brings it back at once, to be judged on the cursor that caught up. It may hold a read of its own (a
// store read of its store, say) until that read is due, ReadRetryAfter after the read before it
// began; it then makes the read, which the daemon answers, and is acknowledged.
const (
	readRuleWindow  = 3 * time.Second
	readRuleCatchUp = 75 * time.Second
	readRuleSettle  = 2 * time.Second
	readRuleFloor   = 2*ReadRetryAfter + 15*time.Second
)

// readRuleInvariants is each invariant the test checks, by the number a failure names it with.
var readRuleInvariants = map[int]string{
	1: "no event of a store other than the cursor's is applied",
	2: "once the inputs stop and the setting's daemon answers, the cursor reaches the daemon's sequence and store within about a minute",
	3: "no message is held past about 11 minutes",
	4: "a project starts at most one whole read a minute",
}

// TestAnySequenceOfInputsAppliesNoOtherStoreCatchesUpHoldsNoMessageLongAndReadsOnceAMinute: R3's
// read rule, over random sequences of the inputs its cases name. Each seed is a subtest on a rig of
// its own (its own database and stream). Its steps, drawn from the seed (math/rand/v2, PCG):
//   - the daemon behind the setting's URL commits one to three events, each moving INFRA-1's phase
//     to a value that names the store and the sequence, and publishes them as one message; or drops
//     the message, a gap the stream never holds; or publishes a message whose seq its events do not
//     reach; or boots under a new run at the next sequence, sometimes moving its schema; or
//     publishes a transaction split in two parts;
//   - a daemon the setting named before (the recorded old store, mostly) commits and publishes, or
//     boots; a foreign store that no URL ever serves commits and publishes, or boots;
//   - a burst: the answers of the daemon the setting names are held while a read is made (for a gap;
//     by the message holding the owed gap read, which a take-over brings back; or at a write of the
//     same URL or of another daemon), stateMaxWaiting messages fill the project's runner and one to
//     four more arrive past the cap near the end of the read's minute, the first sometimes of a
//     dropped store; then the answer is let go;
//   - an outcome for the next reads of the setting's daemon: good, refused (refusesFor, or refuses
//     until it next commits), stalled (each RequestTimeout on the intake's clock), slow, or refused
//     a minute late, several reads in a row; or the daemon stops answering for 8 to 14 reads, each
//     refused a minute late, while a message past a gap holds the read and its redeliveries make
//     them: a hold goes back stateMaxHolds times at the most, and fewer where the refusals end
//     first (stopsAnsweringStep);
//   - a write of the setting: the same URL, another daemon in a store of its own, another daemon that
//     serves the same store (the daemon moved), or back to an earlier URL;
//   - a redeploy: the daemon behind the setting's URL comes to serve the old store, an earlier
//     daemon's store or a store of its own, with no write, and boots there;
//   - a take-over of the durable; the intake's clock moving on 5 to 70 seconds;
//   - where the row turns heldStarts on, which every seed a variable names does, two compound steps
//     drawn from a second stream of the seed (heldStartStep), each one step in 16: a delete of the
//     setting and a write of the same URL, twice, the second pair once the intake is idle after the
//     first's wake, and a message of the setting's daemon, which then holds the starting read where
//     the cursor follows no daemon and that read is not due; then a third write of the same URL, or
//     the intake's clock moving past the minute and a take-over;
//   - where the row turns sources on, which every seed a variable names does, three steps of the
//     project's read source drawn from a third stream of the seed (sourceStep), each one step in
//     16: the project's daemon takes the release that answers the snapshot request, or rolls back
//     to one that answers none, and boots; or a delete of the setting forgets the project's daemon,
//     whose source is then the bus. A daemon whose release answers takes each request as its
//     address would serve a read (snapshotOfModel), and one whose release answers none leaves the
//     read to its address, or to nothing where the project names none.
//
// The model keeps each store's sequence, run, schema and INFRA-1's latest phase, and each fake
// daemon serves the store it is behind (daemonStateIn): a daemon commits before it publishes, so no
// message carries an event the daemon's served state does not hold. After each step it checks
// invariants 1, 3 and 4, and invariant 2's cheap form; once the steps end, the setting's daemon
// answers its reads (and publishes its next message where its last events were never published,
// since no message shows them), the intake's clock moves past ReadRetryAfter, and it checks all
// four:
//  1. No observed value of INFRA-1's phase names a store that no URL ever served behind the setting,
//     or a value no daemon committed; at the end the current value is the setting's daemon's latest.
//  2. The cursor reaches the daemon's sequence and store within readRuleCatchUp. The one exception R3
//     allows is a failed read that no message holds (the cursor owes a read, names no holder, and
//     the last read failed or a holder went back stateMaxHolds times), which waits for the project's
//     next message: there the daemon publishes its next message and the wait starts again. A cursor
//     that is behind with nothing pending and owes no read, or names a holder no delivery brings
//     back, fails the sequence. Its cheap form, after each step: where the intake is idle, a cursor
//     that follows the setting's URL and owes no read holds a store, and is not behind a delivered
//     message of it (checkIdleCursor).
//  3. No hold goes back to the stream more than stateMaxHolds times: each count the cursor counts a
//     hold to, and each handBack heldLine logs, is stateMaxHolds at the most, a message's count
//     starts again only once its hold ended, and no message goes back on a count that did not move
//     (checkHandBacks); and the durable's ack floor reaches the last message (finishedThrough):
//     within readRuleSettle, or within readRuleFloor of a take-over that brings back at once each
//     message handed back with a delay. The take-over comes after invariant 2 is checked, so it
//     reads nothing that check needs.
//  4. Consecutive whole reads of the project start at least ReadRetryAfter apart on the intake's
//     clock, whatever their reasons, with no exemption: a starting read, the read right after a
//     good starting read and the starting reads of two writes of the setting within a minute
//     included (read-rule-cases v11, cursor.readFor). legion_reads.read_at is the read's time once
//     the daemon answered (fetchWhole), not its start, so the start is last_read_started_at as
//     the read's row finds it on the cursor when it is inserted (readStartsTrigger).
//
// With no variable set it runs readRuleRows, each with the heldStarts and the sources its row sets.
// LEGION_READ_RULE_SEED=<n> runs that seed alone, LEGION_READ_RULE_SEEDS=<from>-<to> each seed of
// the range, both with heldStarts and sources on, and LEGION_READ_RULE_STEPS=<n> sets the steps of
// every sequence. A failure names the seed, the step, the invariant, every step drawn so far and
// how to run the sequence alone.
// Each seed is a parallel subtest: it holds a rig of its own — its own database (storetest.Open),
// its own NATS account (testnats.URL), its own fake daemons and its own intake, whose clock,
// logger and client window are the rig's (Intake.clock, Intake.log, Intake.stateOptions) — so the
// seeds share nothing but the test process. The intake's clock is the module's fake
// (intakeClock), which moves only where a step or a wait moves it, and the hand-backs come back on
// it (intakeRig.park): each wait of a sequence ends at its event, the rig quiet among them
// (intakeRig.quiet), or moves the clock on to the next deadline armed on it within the budget the
// step or the end names (intakeRig.runUntil), a budget that bounds the wait's wall-clock time too.
// The parent is parallel too, and the seeds run beside the package's other parallel tests,
// storetest.DefaultParallel at once (TestMain).
func TestAnySequenceOfInputsAppliesNoOtherStoreCatchesUpHoldsNoMessageLongAndReadsOnceAMinute(t *testing.T) {
	t.Parallel()
	for _, row := range readRuleRowsOf(t) {
		t.Run(fmt.Sprintf("seed=%d", row.seed), func(t *testing.T) {
			t.Parallel()
			newReadRuleModel(t, row).run()
		})
	}
}

// readRuleRowsOf is the sequences the variables name (LEGION_READ_RULE_SEED,
// LEGION_READ_RULE_SEEDS, LEGION_READ_RULE_STEPS), each with heldStarts on, or readRuleRows with
// none set. A value that does not parse fails the test, naming it.
func readRuleRowsOf(t *testing.T) []readRuleRow {
	t.Helper()
	steps := 0
	if value := os.Getenv("LEGION_READ_RULE_STEPS"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 {
			t.Fatalf("LEGION_READ_RULE_STEPS=%q is not a count of steps of at least 1", value)
		}
		steps = parsed
	}
	parseSeed := func(name, value string) uint64 {
		seed, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			t.Fatalf("%s=%q: %q is not a seed (an unsigned integer)", name, os.Getenv(name), value)
		}
		return seed
	}
	one, seeds := os.Getenv("LEGION_READ_RULE_SEED"), os.Getenv("LEGION_READ_RULE_SEEDS")
	var rows []readRuleRow
	switch {
	case one != "" && seeds != "":
		t.Fatalf("LEGION_READ_RULE_SEED=%q and LEGION_READ_RULE_SEEDS=%q are both set: set one of them", one, seeds)
	case one != "":
		rows = []readRuleRow{{seed: parseSeed("LEGION_READ_RULE_SEED", one), heldStarts: true, sources: true}}
	case seeds != "":
		from, to, found := strings.Cut(seeds, "-")
		if !found {
			t.Fatalf("LEGION_READ_RULE_SEEDS=%q is not a range <from>-<to>", seeds)
		}
		first, last := parseSeed("LEGION_READ_RULE_SEEDS", from), parseSeed("LEGION_READ_RULE_SEEDS", to)
		if last < first {
			t.Fatalf("LEGION_READ_RULE_SEEDS=%q ends before it begins", seeds)
		}
		for seed := first; seed <= last; seed++ {
			rows = append(rows, readRuleRow{seed: seed, heldStarts: true, sources: true})
		}
	default:
		rows = append(rows, readRuleRows...)
	}
	for i := range rows {
		switch {
		case steps > 0:
			rows[i].steps = steps
		case rows[i].steps == 0:
			rows[i].steps = readRuleDefaultSteps
		}
	}
	return rows
}

// modelStore is one daemon store as the model knows it: its name in the phase values (s<n> for a
// store a daemon serves, f<n> for a foreign store that no URL ever serves), its stateId, its run,
// the sequence it has committed and INFRA-1's phase there, its schema version, and the highest
// sequence a message of it has carried (published), which a whole read of its daemon also covers.
type modelStore struct {
	name, id  string
	run       int
	seq       int
	published int
	phase     string
	schema    int64
}

// state is the state document the store's daemon serves: daemonStateIn at the store's sequence,
// store and run, INFRA-1 in its latest phase, at the store's schema version.
func (s *modelStore) state() string {
	body := daemonStateIn("INFRA", s.seq, inPhase(s.phase), s.id, runID(s.run))
	if s.schema != stateSchema {
		body = strings.Replace(body, fmt.Sprintf(`"schemaVersion":%d`, stateSchema), fmt.Sprintf(`"schemaVersion":%d`, s.schema), 1)
	}
	return body
}

// runID is the run id of the model's run n.
func runID(n int) string { return fmt.Sprintf("00000000-0000-4000-9000-%012x", n) }

// modelDaemon is one fake daemon, the store it serves now, whether the setting ever named its URL,
// whether its release answers the snapshot request (answers, which the rig's responder reads), and
// the generation of the outcome its reads have (reset), which a stall or a lag that re-arms itself
// checks, so a later outcome is not undone by an earlier one.
type modelDaemon struct {
	name       string
	fake       *fakeDaemon
	store      *modelStore
	named      bool
	answers    atomic.Bool
	generation atomic.Uint64
}

// readRuleModel is one seed's rig and model: the steps drawn so far, each store and daemon, the
// daemon behind the setting's URL, the daemon the setting named before the last write that named
// another (old), every store a URL served while the setting named it (behind), and the store each
// phase value names (values). random is the seed's stream every step kind is drawn from,
// heldRandom the second stream the held starting read's steps are drawn from (heldStartStep), and
// sourceRandom the third, the read source's steps' (sourceStep), each nil where the row leaves its
// steps off. addressed is whether INFRA has an address, typed or retired, which a delete takes and
// a write gives; where it has none its source is the bus. answering is the daemon the rig's
// responder answers INFRA's snapshot requests as (snapshotOfModel): the setting's daemon, the
// project's daemon whether or not an address names it. meets is the row's, and
// snapshotDeletes and snapshotWrites count the deletes and the writes of INFRA's setting made while
// a snapshot recorded the project (recordedFromSnapshot), which checkSourceCases reads. valuesRead
// (the newest observation of INFRA-1's phase checked), handBacks and lastRead (the newest whole
// read of INFRA checked, nil before the first) are what checkValues, checkHandBacks and
// checkReadsApart carry from one step to the next, so each reads only what the steps since added.
type readRuleModel struct {
	t          *testing.T
	trace      *holdDecisionTrace
	tracePool  *store.Pool
	rig        *intakeRig
	random     *rand.Rand
	heldRandom *rand.Rand
	// sourceRandom, addressed and answering are the read source's (sourceStep).
	sourceRandom    *rand.Rand
	addressed       bool
	answering       atomic.Pointer[modelDaemon]
	meets           sourceCase
	snapshotDeletes int
	snapshotWrites  int
	seed            uint64
	total           int
	steps           []string
	took            []time.Duration
	failed          bool
	stores          []*modelStore
	foreign         []*modelStore
	daemons         []*modelDaemon
	setting         *modelDaemon
	old             *modelDaemon
	behind          map[*modelStore]bool
	values          map[string]*modelStore
	commits         int
	runs            int
	valuesRead      int64
	handBacks       handBackLog
	lastRead        *readRuleRead
}

// handBackLog carries the committed cursor decisions checked by the previous step.
type handBackLog struct {
	read   int
	change int64
	holder int64
	holds  int
	last   map[int64]int
	ended  map[int64]bool
}

// newReadRuleModel opens row's rig with INFRA's setting naming daemon A, in store s0 at 10, starts
// the intake and waits for its good starting read.
func newReadRuleModel(t *testing.T, row readRuleRow) *readRuleModel {
	t.Helper()
	return newReadRuleModelOn(t, row, newIntakeRig(t))
}

// newReadRuleModelOn is newReadRuleModel on rig, which a test may set up before its intake starts.
func newReadRuleModelOn(t *testing.T, row readRuleRow, rig *intakeRig) *readRuleModel {
	t.Helper()
	seed := row.seed
	m := &readRuleModel{
		t: t, seed: seed, total: row.steps, random: rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
		behind: map[*modelStore]bool{}, values: map[string]*modelStore{}, addressed: true, meets: row.meets,
		handBacks: handBackLog{last: map[int64]int{}, ended: map[int64]bool{}},
	}
	if row.heldStarts {
		m.heldRandom = rand.New(rand.NewPCG(seed^0xd1b54a32d192ed03, seed))
	}
	if row.sources {
		m.sourceRandom = rand.New(rand.NewPCG(seed^0x8bb84b93962eacc9, seed^0x2545f4914f6cdd1d))
	}
	t.Cleanup(func() {
		if t.Failed() && !m.failed {
			t.Logf("seed %d failed outside its invariants; reproduce it alone with %s\n%s", seed, m.alone(), m.stepList())
		}
	})
	m.rig = rig
	m.trace = newHoldDecisionTrace()
	m.tracePool = storetest.Traced(t, rig.database.Pool, m.trace, nil)
	m.holdDecisionTrigger()
	m.rig.windowed(readRuleWindow)
	m.readStartsTrigger()
	first := m.newStore(false, 10)
	a := m.newDaemon(first)
	seedLegionProject(t, m.rig.database, "INFRA", a.fake.URL)
	a.named, m.setting, m.behind[first] = true, a, true
	m.answering.Store(a)
	if row.sources {
		m.rig.answerSnapshots(m.snapshotOfModel)
	}
	m.startIntake()
	m.rig.awaitStartingRead("INFRA")
	return m
}

// startIntake gives each intake the traced test pool; the rig's control queries use its own pool.
func (m *readRuleModel) startIntake() {
	m.rig.startWith(func(in *Intake) { in.pool = m.tracePool })
}

type holdTraceKey struct{}

type holdTraceStatement struct {
	pid     uint32
	kind    string
	inTx    bool
	counted bool
	count   int
}

type holdTraceConnection struct {
	pending                    []holdTraceStatement
	ready                      []holdTraceStatement
	begins, commits, rollbacks int
}

// oweStatement is the text of owe's update of a cursor that no other update holds: oweAgain's
// update also appends to read_reasons, from an array it selects, and moves no hold, so the trace
// and the trigger (holdDecisionTrigger) each read owe alone by owe's array parameter, and a
// decision the trigger records as an owe is one the trace holds a statement of.
const oweStatement = "set read_reasons = read_reasons || $2::text[]"

// holdDecisionTrace captures the bound hold count of each owe statement. It publishes statements
// only after commit and drops rolled-back statements, so they pair with committed trigger rows.
type holdDecisionTrace struct {
	mu      sync.Mutex
	conns   map[uint32]*holdTraceConnection
	err     error
	counted int
}

func newHoldDecisionTrace() *holdDecisionTrace {
	return &holdDecisionTrace{conns: map[uint32]*holdTraceConnection{}}
}

func (tr *holdDecisionTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	sql := strings.TrimSpace(strings.ToLower(data.SQL))
	stmt := holdTraceStatement{pid: conn.PgConn().PID(), inTx: conn.PgConn().TxStatus() != 'I'}
	switch {
	case strings.Contains(sql, oweStatement):
		stmt.kind = "owe"
		if len(data.Args) != 5 {
			tr.mu.Lock()
			tr.err = fmt.Errorf("owe has %d arguments, want 5", len(data.Args))
			tr.mu.Unlock()
		} else if count, ok := data.Args[4].(*int); ok && count != nil {
			stmt.counted, stmt.count = true, *count
		}
	case sql == "begin":
		stmt.kind = "begin"
	case sql == "commit":
		stmt.kind = "commit"
	case sql == "rollback":
		stmt.kind = "rollback"
	case strings.HasPrefix(sql, "rollback to") || strings.HasPrefix(sql, "savepoint"):
		stmt.kind = "savepoint"
	default:
		return ctx
	}
	return context.WithValue(ctx, holdTraceKey{}, stmt)
}

func (tr *holdDecisionTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	stmt, ok := ctx.Value(holdTraceKey{}).(holdTraceStatement)
	if !ok {
		return
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	state := tr.conns[stmt.pid]
	if state == nil {
		state = &holdTraceConnection{}
		tr.conns[stmt.pid] = state
	}
	if stmt.kind == "savepoint" || (stmt.kind == "commit" && data.Err != nil) {
		tr.err = fmt.Errorf("cannot pair decisions after %s: %v", stmt.kind, data.Err)
		return
	}
	if data.Err != nil {
		return
	}
	switch stmt.kind {
	case "begin":
		state.begins++
	case "owe":
		if stmt.inTx {
			state.pending = append(state.pending, stmt)
		} else {
			state.ready = append(state.ready, stmt)
		}
	case "commit":
		state.commits++
		if data.CommandTag.String() == "ROLLBACK" {
			state.pending = nil
		} else {
			state.ready = append(state.ready, state.pending...)
			state.pending = nil
		}
	case "rollback":
		state.rollbacks++
		state.pending = nil
	}
}

func (m *readRuleModel) holdDecisionTrigger() {
	for _, statement := range []string{
		`create table read_rule_decisions (id bigserial primary key, pid integer not null, xact bigint not null,
			is_owe boolean not null, query_text text not null, old_holder bigint, old_holds integer not null,
			holder bigint, holds integer not null, released bigint[] not null)`,
		`create table read_rule_good_reads (xact bigint primary key)`,
		`create function read_rule_decision() returns trigger language plpgsql as $$
		begin
			insert into read_rule_decisions (pid, xact, is_owe, query_text, old_holder, old_holds, holder, holds, released)
			values (pg_backend_pid(), txid_current(),
				position('` + oweStatement + `' in current_query()) > 0, current_query(),
				old.read_holder, old.read_holds, new.read_holder, new.read_holds, new.released_holders);
			return null;
		end $$`,
		`create trigger read_rule_decision after update on legion_event_cursors
			for each row when (new.project = 'INFRA') execute function read_rule_decision()`,
		`create function read_rule_good_read() returns trigger language plpgsql as $$
		begin
			insert into read_rule_good_reads (xact) values (txid_current()) on conflict do nothing;
			return null;
		end $$`,
		`create trigger read_rule_good_read after insert on legion_reads
			for each row when (new.project = 'INFRA' and new.kind = 'read' and new.ok) execute function read_rule_good_read()`,
	} {
		if _, err := m.rig.database.Pool.Exec(context.Background(), statement); err != nil {
			m.t.Fatalf("record hold decisions: %v", err)
		}
	}
}

// readStartsTrigger records in the rig's database the start of each whole read beside its
// legion_reads row: as a row of kind read is inserted, the trigger copies the project's cursor's
// last_read_started_at for it. That is the read's own start (wholeRead.started): readWhole wrote
// it on the cursor before it called the daemon (read-rule-cases row 7.6), in a statement of its
// own that committed before recordWhole's transaction inserts the row, and no other read of the
// project begins in between. recordWhole's write of the cursor after the row changes nothing
// there, since it keeps the later of the two starts, which are one. A read whose record is
// dropped, since the setting moved meanwhile, inserts no row, so the trigger never gives its start
// to another read. The trigger never fails a write of the intake.
func (m *readRuleModel) readStartsTrigger() {
	for _, statement := range []string{
		`create table read_rule_read_starts (id bigserial primary key, read_id bigint, started timestamptz)`,
		`create function read_rule_read_start() returns trigger language plpgsql as $$
		begin
			insert into read_rule_read_starts (read_id, started)
			select new.id, last_read_started_at from legion_event_cursors
			where project = new.project and last_read_started_at is not null;
			return null;
		end
		$$`,
		`create trigger read_rule_read_start after insert on legion_reads
			for each row when (new.kind = 'read') execute function read_rule_read_start()`,
	} {
		if _, err := m.rig.database.Pool.Exec(context.Background(), statement); err != nil {
			m.t.Fatalf("record the start of each whole read: %v", err)
		}
	}
}

// newStore is a store the model counts from seq, with a phase value of its own there.
func (m *readRuleModel) newStore(foreign bool, seq int) *modelStore {
	prefix, count := "s", len(m.stores)-len(m.foreign)
	if foreign {
		prefix, count = "f", len(m.foreign)
	}
	m.runs++
	s := &modelStore{
		name: fmt.Sprintf("%s%d", prefix, count), id: fmt.Sprintf("00000000-0000-4000-8000-%012x", len(m.stores)+1),
		run: m.runs, seq: seq, published: seq, schema: stateSchema,
	}
	s.phase = m.value(s)
	m.stores = append(m.stores, s)
	if foreign {
		m.foreign = append(m.foreign, s)
	}
	return s
}

// newDaemon is a fake daemon serving store, named by the next letter (D<n> past Z).
func (m *readRuleModel) newDaemon(store *modelStore) *modelDaemon {
	name := fmt.Sprintf("D%d", len(m.daemons))
	if len(m.daemons) < 26 {
		name = string(rune('A' + len(m.daemons)))
	}
	d := &modelDaemon{name: name, fake: newFakeDaemon(m.t, store.state()), store: store}
	m.daemons = append(m.daemons, d)
	return d
}

// value is INFRA-1's phase at store s's sequence, naming the store, the sequence and the commit.
func (m *readRuleModel) value(s *modelStore) string {
	m.commits++
	value := fmt.Sprintf("%s.%d#%d", s.name, s.seq, m.commits)
	m.values[value] = s
	return value
}

// refresh has every daemon behind store s serve its state as it stands.
func (m *readRuleModel) refresh(s *modelStore) {
	for _, d := range m.daemons {
		if d.store == s {
			d.fake.serves(s.state())
		}
	}
}

// commit commits n events to store s, each moving INFRA-1's phase, and answers them.
func (m *readRuleModel) commit(s *modelStore, n int) []map[string]any {
	var events []map[string]any
	for range n {
		s.seq++
		s.phase = m.value(s)
		events = append(events, change(s.seq, "INFRA-1", moved("phase", s.phase)))
	}
	m.refresh(s)
	return events
}

// boot commits a boot of store s under a new run at its next sequence, moving its schema where
// schemaMoved is set, and answers the event.
func (m *readRuleModel) boot(s *modelStore, schemaMoved bool) map[string]any {
	m.runs++
	s.run = m.runs
	s.seq++
	if schemaMoved {
		s.schema++
	}
	m.refresh(s)
	return booted(s.seq, s.schema, 2)
}

// publish publishes events of store s as one message, more of its transaction to come where more
// is set.
func (m *readRuleModel) publish(s *modelStore, more bool, events ...map[string]any) {
	m.rig.publishIn("INFRA", runID(s.run), s.id, time.Now().UTC().Truncate(time.Microsecond), more, events...)
	if !more {
		s.published = max(s.published, events[len(events)-1]["seq"].(int))
	}
}

// publishMalformed publishes a message of store s whose seq is the last of events, carrying every
// event but the last: a message whose seq its events do not reach, which does not decode.
func (m *readRuleModel) publishMalformed(s *modelStore, events []map[string]any) {
	m.rig.publishMessage("INFRA", map[string]any{
		"project": "INFRA", "run": runID(s.run), "stateId": s.id, "firstSeq": events[0]["seq"], "seq": events[len(events)-1]["seq"],
		"at": time.Now().UTC().Format("2006-01-02T15:04:05.000000Z"), "events": events[:len(events)-1],
	})
}

// write writes INFRA's setting naming d's URL and signals the write's wake (intakeRig.wakeUp),
// unless a wake is signalled already, which reads the settings as they stand once it is heard. The
// rig counts the wake, so the rig is quiet only once the intake has handled it. INFRA has an address
// from the write on, typed, and d is the daemon that answers its snapshot requests. A write onto the
// project while a snapshot records it counts in snapshotWrites.
func (m *readRuleModel) write(d *modelDaemon) {
	if m.recordedFromSnapshot() {
		m.snapshotWrites++
	}
	if _, err := PutSettings(m.t.Context(), m.rig.database.Pool, "INFRA", d.fake.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		m.t.Fatalf("write INFRA's setting naming %s: %v", d.name, err)
	}
	m.rig.wakeUp()
	if d != m.setting {
		m.old = m.setting
	}
	d.named, m.setting, m.behind[d.store] = true, d, true
	m.addressed = true
	m.answering.Store(d)
}

// recordedFromSnapshot reports whether a snapshot records INFRA: its cursor follows the bus
// (BusIdentity), with no address, and holds the store a good snapshot read gave it.
func (m *readRuleModel) recordedFromSnapshot() bool {
	c := cursorOf(m.t, m.rig.database, "INFRA")
	return c.stateURL == BusIdentity && c.stateID != nil
}

// earlier is a daemon the setting named before that is not behind its URL now, nil for none.
func (m *readRuleModel) earlier() *modelDaemon {
	var candidates []*modelDaemon
	for _, d := range m.daemons {
		if d.named && d != m.setting {
			candidates = append(candidates, d)
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	return candidates[m.random.IntN(len(candidates))]
}

// foreignStore is one of up to three foreign stores, counting near the setting's store's sequence,
// so a message of it can follow the cursor.
func (m *readRuleModel) foreignStore() *modelStore {
	if len(m.foreign) == 0 || (len(m.foreign) < 3 && m.random.IntN(3) == 0) {
		return m.newStore(true, max(1, m.setting.store.seq-1+m.random.IntN(3)))
	}
	return m.foreign[m.random.IntN(len(m.foreign))]
}

// droppedStore is the store of a burst's message past the cap that the cursor may drop: the old
// store where it is not the setting's, and a foreign store otherwise. Whether the cursor drops it
// is cursor.forgets' rule: a foreign store, for one, is dropped only once the cursor marks it.
func (m *readRuleModel) droppedStore() *modelStore {
	if m.old != nil && m.old.store != m.setting.store {
		return m.old.store
	}
	return m.foreignStore()
}

// reset gives d's reads no outcome of their own: every read answers d's state. It answers the new
// outcome generation.
func (d *modelDaemon) reset() uint64 {
	generation := d.generation.Add(1)
	d.fake.stalls(nil)
	d.fake.refusesFor(0, 0)
	d.fake.lagsNext(nil)
	d.fake.serves(d.store.state())
	return generation
}

// record appends one step's line to the steps drawn so far.
func (m *readRuleModel) record(format string, args ...any) {
	m.steps = append(m.steps, fmt.Sprintf(format, args...))
}

// span names events of store s: s<n> 12, or s<n> 12-14.
func span(s *modelStore, events []map[string]any) string {
	first, last := events[0]["seq"].(int), events[len(events)-1]["seq"].(int)
	if first == last {
		return fmt.Sprintf("%s %d", s.name, first)
	}
	return fmt.Sprintf("%s %d-%d", s.name, first, last)
}

// readRuleSteps is each kind of step and its weight: a sequence of 30 to 60 steps meets most kinds.
var readRuleSteps = []struct {
	weight int
	step   func(*readRuleModel)
}{
	{28, (*readRuleModel).commitStep},
	{8, (*readRuleModel).oldStoreStep},
	{6, (*readRuleModel).foreignStep},
	{5, (*readRuleModel).burstStep},
	{12, (*readRuleModel).outcomeStep},
	{3, (*readRuleModel).stopsAnsweringStep},
	{11, (*readRuleModel).writeStep},
	{5, (*readRuleModel).redeployStep},
	{5, (*readRuleModel).takeOverStep},
	{20, (*readRuleModel).clockStep},
}

// run draws and runs the sequence's steps, each followed by the cheap invariants once its messages
// reach the intake and the rig is quiet (settle), and then ends the inputs and checks all four
// (finish). Where the row turns heldStarts on, each step first draws from the second stream whether
// it is one of the held starting read's (heldStartStep), and where the row turns sources on, from
// the third whether it is one of the read source's (sourceStep), and draws nothing from the seed's
// stream where it is.
func (m *readRuleModel) run() {
	total := 0
	for _, kind := range readRuleSteps {
		total += kind.weight
	}
	for index := range m.total {
		began := time.Now()
		if !m.heldStartStep() && !m.sourceStep() {
			draw := m.random.IntN(total)
			for _, kind := range readRuleSteps {
				if draw < kind.weight {
					kind.step(m)
					break
				}
				draw -= kind.weight
			}
		}
		m.settle()
		m.checkValues(index)
		m.checkHandBacks(index)
		m.checkReadsApart(index)
		m.checkIdleCursor(index)
		m.took = append(m.took, time.Since(began))
	}
	m.t.Logf("seed %d:\n%s", m.seed, m.stepList())
	m.finish()
}

// settle waits up to 10 s for every message published so far to have been delivered to the intake,
// and then for the rig to be quiet (intakeRig.quiet): each message judged, acknowledged or parked
// to come back on the rig's clock, no read in flight, every wake handled and no work queued on a
// runner. The rig's clock does not move meanwhile, and nothing moves it until the next step does,
// so the checks after settle read the state the step left.
func (m *readRuleModel) settle() {
	testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { return m.rig.consumerInfo().NumPending == 0 })
	testwait.Until(m.t, "the rig to be quiet once the step's messages reached the intake", m.rig.quiet)
}

// commitStep: the daemon behind the setting's URL commits and publishes, drops a message, publishes
// one that does not decode, boots, or publishes a split transaction.
func (m *readRuleModel) commitStep() {
	d, s := m.setting, m.setting.store
	switch kind := m.random.IntN(10); {
	case kind < 6:
		events := m.commit(s, 1+m.random.IntN(3))
		m.record("%s commits %s and publishes it", d.name, span(s, events))
		m.publish(s, false, events...)
	case kind < 8 && m.random.IntN(3) == 0:
		events := m.commit(s, 2)
		m.record("%s commits %s and publishes a message of it whose seq its events do not reach", d.name, span(s, events))
		m.publishMalformed(s, events)
	case kind < 8:
		events := m.commit(s, 1+m.random.IntN(2))
		m.record("%s commits %s and drops its message: a gap the stream never holds", d.name, span(s, events))
	case kind < 9:
		schemaMoved := m.random.IntN(4) == 0
		event := m.boot(s, schemaMoved)
		m.record("%s boots %s under run r%d at %d, schema %d", d.name, s.name, s.run, s.seq, s.schema)
		m.publish(s, false, event)
	default:
		events := m.commit(s, 2+m.random.IntN(2))
		split := 1 + m.random.IntN(len(events)-1)
		m.record("%s commits %s and publishes it in two parts, %s and %s", d.name, span(s, events), span(s, events[:split]), span(s, events[split:]))
		m.publish(s, true, events[:split]...)
		m.publish(s, false, events[split:]...)
	}
}

// oldStoreStep: a daemon the setting named before, mostly the one the last write that named
// another replaced, commits and publishes, or boots.
func (m *readRuleModel) oldStoreStep() {
	d := m.old
	if d == nil || m.random.IntN(10) < 3 {
		if earlier := m.earlier(); earlier != nil {
			d = earlier
		}
	}
	if d == nil {
		m.foreignStep()
		return
	}
	s := d.store
	if m.random.IntN(5) == 0 {
		event := m.boot(s, false)
		m.record("%s, named before, boots %s under run r%d at %d", d.name, s.name, s.run, s.seq)
		m.publish(s, false, event)
		return
	}
	events := m.commit(s, 1+m.random.IntN(2))
	m.record("%s, named before, commits %s and publishes it", d.name, span(s, events))
	m.publish(s, false, events...)
}

// foreignStep: a foreign store, which no URL ever serves, commits and publishes, or boots.
func (m *readRuleModel) foreignStep() {
	f := m.foreignStore()
	if m.random.IntN(5) == 0 {
		event := m.boot(f, false)
		m.record("foreign store %s boots under run r%d at %d", f.name, f.run, f.seq)
		m.publish(f, false, event)
		return
	}
	events := m.commit(f, 1+m.random.IntN(2))
	m.record("foreign store %s commits %s and publishes it", f.name, span(f, events))
	m.publish(f, false, events...)
}

// burstStep: the answers of the daemon a read reads are held while the read is made - for a gap
// with the read due; by the message that holds the owed gap read, which a take-over brings back
// once the read is due; or at a write of the same URL or of another daemon - stateMaxWaiting
// messages of the setting's store fill the project's runner, the intake's clock moves to a few
// seconds before the read's minute ends, one to four messages arrive past the cap (the first
// sometimes of a store the cursor drops: after a write naming another daemon, the store that write
// replaces), and the answer is let go once every message past the cap is judged
// (intakeRig.judgedOrWaiting). Whether the read began is the first of its outcomes (decided),
// within 3 s of wall-clock time: the read reached the daemon, the wake or the take-over deferred
// it to the end of its minute, or a message holds it, parked to come back on the rig's clock.
func (m *readRuleModel) burstStep() {
	trigger := m.random.IntN(4)
	past := 1 + m.random.IntN(4)
	left := time.Duration(2+m.random.IntN(8)) * time.Second
	withDropped := m.random.IntN(3) == 0
	held, how, fill := m.setting, "a message past a gap, the read due", stateMaxWaiting-1
	switch trigger {
	case 1:
		how = "the redelivery of a message past a gap that holds the owed read, which a take-over brings back once the read is due"
	case 2:
		how, fill = "a write of the same URL", stateMaxWaiting
	case 3:
		held = m.newDaemon(m.newStore(false, 3+m.random.IntN(18)))
		how, fill = fmt.Sprintf("a write naming another daemon %s in store %s at %d", held.name, held.store.name, held.store.seq), stateMaxWaiting
		withDropped = withDropped || m.random.IntN(2) == 0
	}
	var dropped *modelStore
	switch {
	case withDropped && trigger == 3:
		dropped = m.setting.store
	case withDropped:
		dropped = m.droppedStore()
	}
	line := fmt.Sprintf("burst: %s's answers are held, the read made at %s; %d messages fill the runner, then %d past the cap %s before the read's minute ends",
		held.name, how, fill, past, left)
	if dropped != nil {
		line += fmt.Sprintf(", the first of dropped store %s", dropped.name)
	}
	m.record("%s", line)

	release := held.fake.holds(m.t)
	before := held.fake.served()
	deferred, _ := m.rig.clock.deferrals()
	decided := func() bool {
		if held.fake.served() > before {
			return true
		}
		if calls, _ := m.rig.clock.deferrals(); calls > deferred {
			return true
		}
		c := cursorOf(m.t, m.rig.database, "INFRA")
		if c.readHolder == nil {
			return false
		}
		_, parked := m.rig.parked()[uint64(*c.readHolder)]
		return parked
	}
	switch trigger {
	case 0:
		s := m.setting.store
		m.rig.clock.advance(ReadRetryAfter + time.Second)
		m.commit(s, 1)
		m.publish(s, false, m.commit(s, 1)...)
	case 1:
		// The message past the gap holds the read where it is not due, and makes it, held, where it
		// is; the take-over cuts such a read short and brings the message back either way. Its
		// hand-back is withheld (withholdOf) until the stop has dropped it, so the clock's move past
		// the minute does not bring it back: the take-over does. The take-over waits, up to 3 s of
		// wall-clock time, for the message to be judged: parked, as the read's holder; its read at
		// the daemon; or acknowledged with the intake idle (intakeIdle), as a message that holds no
		// read and calls for none is. The durable's ack floor stays below a message the rig holds
		// parked, the holder of the read the cursor owes, so the message is acknowledged once it is
		// delivered and every message the durable has not acknowledged is one the rig holds parked,
		// which the message is not. A message of a store the cursor drops is acknowledged before the
		// read it calls for (callRead), queued on INFRA's runner behind it, reaches the daemon: the
		// intake is not idle while that call waits or runs, so the wait ends at its read at the
		// daemon, or once the call has ended with no read.
		s := m.setting.store
		m.commit(s, 1)
		holder := m.rig.nextStreamSeq()
		withheld := m.rig.withholdOf(holder)
		m.publish(s, false, m.commit(s, 1)...)
		testwait.Holds(3*time.Second, 20*time.Millisecond, func() bool {
			parked := m.rig.parked()
			if _, out := parked[holder]; out || held.fake.served() > before {
				return true
			}
			info := m.rig.consumerInfo()
			return info.NumPending == 0 && info.Delivered.Stream >= holder && info.NumAckPending == len(parked) && m.intakeIdle()
		})
		m.rig.clock.advance(ReadRetryAfter + time.Second)
		before = held.fake.served()
		m.rig.stop()
		withheld.release()
		m.startIntake()
	default:
		m.write(held)
	}
	testwait.Holds(3*time.Second, 20*time.Millisecond, decided)
	began := held.fake.served() > before
	s := m.setting.store
	for range fill {
		m.publish(s, false, m.commit(s, 1)...)
	}
	// The fill waits on the runner behind the read, unless no read began or it has ended already (a
	// stalled read ends at the stall), so that nothing holds the runner. Either way every message
	// of the fill is delivered before the clock moves (intakeRig.lastStreamSeq).
	testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool {
		info := m.rig.consumerInfo()
		return info.NumPending == 0 && info.Delivered.Stream >= m.rig.lastStreamSeq() &&
			(!began || !m.rig.intake.readsNow("INFRA") || info.NumAckPending >= stateMaxWaiting)
	})
	m.rig.clock.advance(ReadRetryAfter - left)
	for i := range past {
		store := s
		if i == 0 && dropped != nil {
			store = dropped
		}
		m.publish(store, false, m.commit(store, 1)...)
	}
	testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool { return m.rig.consumerInfo().NumPending == 0 })
	testwait.Until(m.t, "every message past the cap to be judged before the held answer goes", func() (string, bool) {
		return m.rig.judgedOrWaiting("INFRA")
	})
	release()
}

// outcomeStep: what the next reads of the daemon behind the setting's URL come to.
func (m *readRuleModel) outcomeStep() {
	d := m.setting
	switch kind := m.random.IntN(6); kind {
	case 0:
		m.record("%s answers its reads", d.name)
		d.reset()
	case 1:
		reads := 1 + m.random.IntN(3)
		m.record("%s refuses its next %d reads with 503", d.name, reads)
		d.reset()
		d.fake.refusesFor(reads, 503)
	case 2:
		m.record("%s refuses every read with 503 until it next commits", d.name)
		d.reset()
		d.fake.refuses(503)
	case 3:
		reads := 1 + m.random.IntN(2)
		m.record("%s stalls its next %d reads, each lasting RequestTimeout on the intake's clock", d.name, reads)
		generation := d.reset()
		var left atomic.Int64
		left.Store(int64(reads))
		d.fake.stalls(func() {
			m.rig.clock.advance(RequestTimeout)
			if left.Add(-1) <= 0 && d.generation.Load() == generation {
				d.fake.stalls(nil)
			}
		})
	case 4:
		late := time.Duration(10+m.random.IntN(41)) * time.Second
		m.record("%s answers its next read %s late on the intake's clock", d.name, late)
		generation := d.reset()
		d.fake.lagsNext(func() {
			if d.generation.Load() == generation {
				m.rig.clock.advance(late)
			}
		})
	default:
		reads := 1 + m.random.IntN(12)
		m.record("%s refuses its next %d reads with 503, each answered RequestTimeout late on the intake's clock", d.name, reads)
		m.refusesLate(d, reads)
	}
}

// refusesLate has d refuse its next reads with 503, each answered RequestTimeout late on the
// intake's clock, so a message that holds the read comes back holdAtLeast after each one.
func (m *readRuleModel) refusesLate(d *modelDaemon, reads int) {
	generation := d.reset()
	d.fake.refusesFor(reads, 503)
	var left atomic.Int64
	left.Store(int64(reads))
	var lag func()
	lag = func() {
		if d.generation.Load() != generation {
			return
		}
		m.rig.clock.advance(RequestTimeout)
		if left.Add(-1) > 0 {
			d.fake.lagsNext(lag)
		}
	}
	d.fake.lagsNext(lag)
}

// stopsAnsweringStep: the daemon behind the setting's URL stops answering for a while, 8 to 14
// reads, each refused RequestTimeout late on the intake's clock. The clock moves past the minute and
// the daemon publishes past a gap, so a message calls for the read, and the step waits while the
// redeliveries of the message that holds it make those reads: stateMaxHolds hand-backs at the
// most, after which the message is let go and the read waits for the project's next message. Each
// refusal moves the clock a minute itself, so each hand-back between two refused reads is
// holdAtLeast, which runUntil moves the clock on to once the rig is quiet: the step waits (reads+2)
// times 1.5 s at the most, of such moves and of wall-clock time alike. The step goes on to the
// checks whether or not the daemon was read that many times: the hold may have let its message go
// first.
func (m *readRuleModel) stopsAnsweringStep() {
	d, s := m.setting, m.setting.store
	reads := 8 + m.random.IntN(7)
	m.record("%s stops answering: it refuses its next %d reads, each RequestTimeout late; the intake's clock moves on %s and %s commits %s, dropped, and %s, published",
		d.name, reads, ReadRetryAfter+time.Second, d.name, span(s, []map[string]any{{"seq": s.seq + 1}}), span(s, []map[string]any{{"seq": s.seq + 2}}))
	m.refusesLate(d, reads)
	before := d.fake.served()
	m.rig.clock.advance(ReadRetryAfter + time.Second)
	m.commit(s, 1)
	m.publish(s, false, m.commit(s, 1)...)
	budget := time.Duration(reads+2) * 1500 * time.Millisecond
	m.rig.runUntil(func() bool { return d.fake.served()-before >= reads }, budget, budget)
}

// writeStep: a write of INFRA's setting naming the same URL, another daemon in a store of its own,
// another daemon serving the setting's store (the daemon moved), or an earlier URL.
func (m *readRuleModel) writeStep() {
	var target *modelDaemon
	switch kind := m.random.IntN(4); kind {
	case 0:
		target = m.setting
		m.record("write of the same URL, %s's", target.name)
	case 2:
		target = m.newDaemon(m.setting.store)
		m.record("write naming another daemon %s that serves %s's store %s (the daemon moved)", target.name, m.setting.name, target.store.name)
	case 3:
		if target = m.earlier(); target != nil {
			m.record("write back to an earlier URL, %s's, serving %s at %d", target.name, target.store.name, target.store.seq)
			break
		}
		fallthrough
	default:
		target = m.newDaemon(m.newStore(false, 3+m.random.IntN(18)))
		m.record("write naming another daemon %s in store %s at %d", target.name, target.store.name, target.store.seq)
	}
	m.write(target)
}

// redeployStep: the daemon behind the setting's URL comes to serve another store with no write of
// the setting - the old store, an earlier daemon's store, or a store of its own - and boots there.
func (m *readRuleModel) redeployStep() {
	d := m.setting
	var target *modelStore
	what := ""
	switch m.random.IntN(3) {
	case 0:
		if m.old != nil && m.old.store != d.store {
			target, what = m.old.store, fmt.Sprintf("the old store, %s's", m.old.name)
		}
	case 1:
		var candidates []*modelDaemon
		for _, earlier := range m.daemons {
			if earlier.named && earlier != d && earlier.store != d.store {
				candidates = append(candidates, earlier)
			}
		}
		if len(candidates) > 0 {
			earlier := candidates[m.random.IntN(len(candidates))]
			target, what = earlier.store, fmt.Sprintf("the store of earlier daemon %s", earlier.name)
		}
	}
	if target == nil {
		target, what = m.newStore(false, 3+m.random.IntN(18)), "a store of its own"
	}
	schemaMoved := m.random.IntN(4) == 0
	d.store = target
	event := m.boot(target, schemaMoved)
	m.behind[target] = true
	m.record("redeploy: %s's URL comes to serve %s, %s, with no write of the setting, and boots under run r%d at %d, schema %d",
		d.name, target.name, what, target.run, target.seq, target.schema)
	m.publish(target, false, event)
}

// takeOverStep: the intake stops, and another takes the durable over.
func (m *readRuleModel) takeOverStep() {
	m.record("take-over")
	m.rig.stop()
	m.startIntake()
}

// clockStep: the intake's clock moves on 5 to 70 seconds.
func (m *readRuleModel) clockStep() {
	by := time.Duration(5+m.random.IntN(66)) * time.Second
	m.record("the intake's clock moves on %s", by)
	m.rig.clock.advance(by)
}

// heldStartStep: where the row turns heldStarts on, two steps in 16, drawn from the second stream
// (heldRandom), one in 16 each, are a compound step that makes a held starting read on purpose
// (heldStart): one ends with a third write of the same URL (read-rule-cases row 6.1b), the other
// with the intake's clock moving past the minute and a take-over (row 7.5). It reports whether it
// ran one; a row that leaves heldStarts off runs none and draws nothing. In the second, the
// hand-back of the message that holds the starting read is withheld until the stop has dropped
// it, so the clock's move past the minute does not bring it back: the take-over does.
func (m *readRuleModel) heldStartStep() bool {
	if m.heldRandom == nil {
		return false
	}
	switch m.heldRandom.IntN(16) {
	case 0:
		m.heldStart("a third write of the same URL", false)
		m.write(m.setting)
	case 1:
		withheld := m.heldStart(fmt.Sprintf("the intake's clock moves on %s and a take-over", ReadRetryAfter+time.Second), true)
		m.rig.clock.advance(ReadRetryAfter + time.Second)
		m.rig.stop()
		withheld.release()
		m.startIntake()
	default:
		return false
	}
	return true
}

// heldStart records a held starting read's step, whose end is then, and makes a cursor that
// follows no daemon and whose starting read a message holds, where the state it starts from allows
// it. A delete of the setting and a write of the same URL reset the cursor, the write naming
// another source than the bus the delete left, and its wake reads the daemon where that read is
// due. Once the intake is idle, a second delete and write reset the cursor again, within the minute
// of that read unless the read stalled or came late, so the starting read is not due. The setting's
// daemon then commits and publishes one event, whose message holds the starting read and goes back
// to the stream for the rest of the minute, and the step ends once the rig is quiet (settle). Where
// a message held a read already, the first delete ends that hold (cursor.reset), and its next
// delivery is finished unapplied. Where withhold is set, it answers the rig's request that
// withholds the next hand-back of that message (withholdOf), for the caller to release; nil
// otherwise.
func (m *readRuleModel) heldStart(then string, withhold bool) *withheldHandBack {
	d, s := m.setting, m.setting.store
	m.record("held starting read: a delete and a write of the same URL, %s's, and a second pair once the intake is idle; %s commits %s and publishes it, which holds the starting read where the cursor follows no daemon and the read is not due; then %s",
		d.name, d.name, span(s, []map[string]any{{"seq": s.seq + 1}}), then)
	rewrite := func() {
		if _, err := DeleteSettings(m.t.Context(), m.rig.database.Pool, "INFRA"); err != nil {
			m.t.Fatalf("delete INFRA's setting: %v", err)
		}
		m.write(d)
	}
	rewrite()
	m.idleAfterWake()
	rewrite()
	m.idleAfterWake()
	var withheld *withheldHandBack
	if withhold {
		withheld = m.rig.withholdOf(m.rig.nextStreamSeq())
	}
	m.publish(s, false, m.commit(s, 1)...)
	m.settle()
	return withheld
}

// idleAfterWake waits for the rig to be quiet after the wake a write signalled (settle): quiet
// holds only once every wake wakeUp sent has been handled (rigState.idle), so the read of the
// wake, where it made one, has ended, and a call it deferred to the end of the read's minute is
// armed on the rig's clock.
func (m *readRuleModel) idleAfterWake() {
	m.settle()
}

// sourceStep: where the row turns sources on, three steps in 16, drawn from the third stream
// (sourceRandom), one in 16 each, are the read source's: the project's daemon takes the release that
// answers the snapshot request and boots (releaseStep); it rolls back to a release that answers
// none and boots; or a delete of the setting forgets the project's daemon (deleteStep). It reports
// whether it ran one; a row that leaves sources off runs none and draws nothing.
func (m *readRuleModel) sourceStep() bool {
	if m.sourceRandom == nil {
		return false
	}
	switch m.sourceRandom.IntN(16) {
	case 0:
		m.releaseStep(true)
	case 1:
		m.releaseStep(false)
	case 2:
		m.deleteStep()
	default:
		return false
	}
	return true
}

// releaseStep: the project's daemon, the setting's, takes the release that answers the snapshot
// request where answers is set, or rolls back to one that answers none, and boots under a new run
// at its next sequence. A boot of a typed address calls for its read (ReadReasonAddress), which a
// good snapshot answer retires.
func (m *readRuleModel) releaseStep(answers bool) {
	d, s := m.setting, m.setting.store
	d.answers.Store(answers)
	event := m.boot(s, false)
	if answers {
		m.record("%s takes the release that answers the snapshot request, and boots %s under run r%d at %d", d.name, s.name, s.run, s.seq)
	} else {
		m.record("%s rolls back to a release that answers no snapshot request, and boots %s under run r%d at %d", d.name, s.name, s.run, s.seq)
	}
	m.publish(s, false, event)
}

// deleteStep: a delete of INFRA's setting forgets the project's daemon (DeleteSettings), and signals
// the write's wake: INFRA has no address from then on, and its source is the bus, which the
// setting's daemon answers where its release answers the snapshot request. A delete of a project
// with no address forgets the daemon a snapshot recorded, where one did, and counts in
// snapshotDeletes.
func (m *readRuleModel) deleteStep() {
	recorded := m.recordedFromSnapshot()
	if recorded {
		m.snapshotDeletes++
	}
	deleted, err := DeleteSettings(m.t.Context(), m.rig.database.Pool, "INFRA")
	if err != nil {
		m.t.Fatalf("delete INFRA's setting: %v", err)
	}
	what := "an address"
	switch {
	case recorded:
		what = "no address, a snapshot recording it"
	case !m.addressed:
		what = "no address"
	}
	m.record("delete of INFRA's setting, which has %s: forgot %t; %s's daemon answers on the bus where its release answers", what, deleted, m.setting.name)
	m.addressed = false
	m.rig.wakeUp()
}

// snapshotOfModel is the rig's responder's answer to a snapshot request of INFRA
// (answerSnapshots): nothing where the daemon it answers as (answering) runs a release that answers
// none, or where its next read stalls, lags or waits, which its address serves; otherwise the whole
// state its next read of the address would serve (fakeDaemon.snapshot), as part 0 and one body part
// of its store and run, or the error its refusal names. An answer the test holds (fakeDaemon.holds)
// waits for the test to let it go.
func (m *readRuleModel) snapshotOfModel(request snapshotRequestSeen) []map[string]any {
	d := m.answering.Load()
	if d == nil || !d.answers.Load() {
		return nil
	}
	body, status, held, ok := d.fake.snapshot()
	if !ok {
		return nil
	}
	if held != nil {
		select {
		case <-held:
		case <-m.t.Context().Done():
			return nil
		}
	}
	var head struct {
		Daemon struct {
			StateSeq int    `json:"stateSeq"`
			StateID  string `json:"stateId"`
			StateRun string `json:"stateRun"`
		} `json:"daemon"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(body), &head) != nil {
		return []map[string]any{partZero(request, rigRun), errorAnswer(request, rigRun, fmt.Sprintf("the state route answered %d", status))}
	}
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write([]byte(body)); err != nil || writer.Close() != nil {
		return []map[string]any{partZero(request, rigRun), errorAnswer(request, rigRun, "gzip the state")}
	}
	piece := base64.StdEncoding.EncodeToString(compressed.Bytes())
	messages := append([]map[string]any{partZero(request, head.Daemon.StateRun)},
		bodyMessages(request, head.Daemon.StateRun, []string{piece}, len(body), head.Daemon.StateSeq)...)
	for _, message := range messages {
		message["stateId"] = head.Daemon.StateID
	}
	return messages
}

// snapshot is what the daemon answers a snapshot request with, as its next read of the address
// would serve it: its body and status, a refusal it counts among its next refused reads included,
// and the gate a held answer waits on (holds), the read counted as one it served. ok is false where
// its next read stalls, lags or waits (stalls, lagsNext, slows), which only its address serves.
func (d *fakeDaemon) snapshot() (body string, status int, held chan struct{}, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stall != nil || d.lag != nil || d.delay > 0 {
		return "", 0, nil, false
	}
	body, status = d.body, d.status
	if d.refusals > 0 {
		d.refusals--
		body, status = refusalBody, d.refusalStatus
	}
	d.reads++
	return body, status, d.held, true
}

// finish ends the inputs: the setting's daemon answers its reads, over the bus too where INFRA has no
// address, publishes its next message where no message carried its last events, and the intake's
// clock moves past ReadRetryAfter. Then the cursor must catch up (invariant 2, and the current value
// of invariant 1), the durable's ack floor reach the last message (invariant 3), and invariants 1, 3
// and 4 hold over the whole sequence. Each wait for the ack floor moves the intake's clock on to each
// deadline armed on it once the rig is quiet (runUntil), within readRuleSettle, and then
// readRuleFloor after the take-over, of such moves and of real time: a message parked past those
// moves is not brought back by them. The sequence must have met each case of the read source its
// row names (checkSourceCases).
func (m *readRuleModel) finish() {
	d, s := m.setting, m.setting.store
	index := m.total
	m.record("end: %s answers its reads", d.name)
	d.reset()
	if !m.addressed && !d.answers.Load() {
		m.record("end: %s takes the release that answers the snapshot request, since INFRA names no address", d.name)
		d.answers.Store(true)
	}
	switch {
	case s.published < s.seq:
		events := m.commit(s, 1)
		m.record("end: %s publishes %s, since no message carried its events after %d", d.name, span(s, events), s.published)
		m.publish(s, false, events...)
	case !m.addressed:
		// A project with no address is read at its next message: a delete leaves its cursor
		// following no daemon, and no take-over or wake reads it.
		events := m.commit(s, 1)
		m.record("end: %s publishes %s, the next message a project with no address is read at", d.name, span(s, events))
		m.publish(s, false, events...)
	}
	m.record("end: the intake's clock moves on %s", ReadRetryAfter+time.Second)
	m.rig.clock.advance(ReadRetryAfter + time.Second)
	ended := time.Now()
	m.awaitCaughtUp(index)
	caughtUp := time.Since(ended)
	last := m.rig.lastStreamSeq()
	if !m.rig.runUntil(m.rig.finishedThrough(last), readRuleSettle, readRuleSettle) {
		m.record("end: take-over, so each message handed back with a delay comes back at once")
		m.rig.stop()
		m.startIntake()
		if !m.rig.runUntil(m.rig.finishedThrough(last), readRuleFloor, readRuleFloor) {
			m.fail(index, 3, "%s after a take-over once INFRA caught up, the durable has not acknowledged every message through stream sequence %d: %+v; hand-backs by stream sequence %v",
				readRuleFloor, last, m.rig.consumerInfo(), m.rig.handBacksOf())
		}
	}
	mostHandBacks := 0
	for _, handBacks := range m.rig.handBacksOf() {
		mostHandBacks = max(mostHandBacks, handBacks)
	}
	transports := map[string]int{}
	for _, line := range m.rig.logRecords(wholeReadLine) {
		transports[fmt.Sprint(line["transport"])]++
	}
	met := m.sourceCasesMet()
	m.t.Logf("seed %d: INFRA caught up %s after the inputs stopped, and the durable acknowledged its last message %s after that; %d whole reads (%d of a snapshot, %d good; %d of the address, %d where no daemon accepted the request), %d retirements of a typed address, %d deletes and %d writes of the setting while a snapshot recorded INFRA, %d hand-backs, %d at the most of one message, %d released after %d",
		m.seed, caughtUp.Round(time.Millisecond), (time.Since(ended) - caughtUp).Round(time.Millisecond), len(m.reads(0)),
		transports[transportSnapshot], met[snapshotRead], transports[transportAddress], met[addressInPlace], met[addressRetired],
		met[recordedDeleted], met[recordedWritten], len(m.rig.logRecords(heldLine)), mostHandBacks, len(m.rig.logRecords(releasedLine)), stateMaxHolds)
	m.checkValues(index)
	m.checkHandBacks(index)
	m.checkReadsApart(index)
	m.checkSourceCases(met)
}

// sourceCasesMet counts each case of the read source the sequence met (sourceCase): the good reads
// that took their snapshot over the bus, the reads no daemon accepted that read the address in
// their place (their line names why, unaccepted), the retirements of an address a write typed
// (retiredLine), and the deletes and the writes of INFRA's setting while a snapshot recorded the
// project (snapshotDeletes, snapshotWrites).
func (m *readRuleModel) sourceCasesMet() map[sourceCase]int {
	met := map[sourceCase]int{
		addressRetired: len(m.rig.logRecords(retiredLine)), recordedDeleted: m.snapshotDeletes, recordedWritten: m.snapshotWrites,
	}
	for _, line := range m.rig.logRecords(wholeReadLine) {
		switch {
		case line["transport"] == transportSnapshot && line["ok"] == true:
			met[snapshotRead]++
		case line["transport"] == transportAddress && line["unaccepted"] != nil:
			met[addressInPlace]++
		}
	}
	return met
}

// checkSourceCases fails the sequence unless met (sourceCasesMet) holds each case of the read source
// its row names (readRuleRow.meets).
func (m *readRuleModel) checkSourceCases(met map[sourceCase]int) {
	var missed []string
	for _, one := range []struct {
		is   sourceCase
		what string
	}{
		{snapshotRead, "good read of a snapshot"},
		{addressInPlace, "read that no daemon accepted and that read the address in its place"},
		{addressRetired, "retirement of an address a write typed"},
		{recordedDeleted, "delete of the setting while a snapshot recorded INFRA"},
		{recordedWritten, "write of the setting while a snapshot recorded INFRA"},
	} {
		if m.meets&one.is != 0 && met[one.is] == 0 {
			missed = append(missed, one.what)
		}
	}
	if len(missed) > 0 {
		m.t.Errorf("seed %d met no %s, which its row in readRuleRows says it meets: give the row a seed that does, or name only the cases it meets\n%s",
			m.seed, strings.Join(missed, "; no "), m.stepList())
	}
}

// awaitCaughtUp waits for INFRA's cursor to reach the setting's daemon's sequence and store, moving
// the intake's clock on to each deadline armed on it once the rig is quiet (runUntil), and fails
// invariant 2 unless the cursor gets there within readRuleCatchUp, of real time and of those moves,
// or fails it at once where the rig is quiet with nothing armed on its clock, so nothing is pending,
// parked or deferred, and the cursor is behind for good. A failed read that no message holds waits
// for the project's next message: there the daemon publishes it, and the wait starts again.
func (m *readRuleModel) awaitCaughtUp(index int) {
	d, s := m.setting, m.setting.store
	nexts := 0
	for {
		if m.rig.runUntil(func() bool {
			c := cursorOf(m.t, m.rig.database, "INFRA")
			return c.stateID != nil && *c.stateID == s.id && c.lastSeq != nil && *c.lastSeq == int64(s.seq)
		}, readRuleCatchUp, readRuleCatchUp) {
			want, _ := json.Marshal(s.phase)
			if got := currentValues(m.t, m.rig.database, "INFRA")["INFRA-1/phase"]; got != string(want) {
				m.fail(index, 1, "INFRA's cursor reached %s's store %s at %d, and INFRA-1's phase is %s, want %s, the daemon's latest", d.name, s.name, s.seq, got, want)
			}
			return
		}
		c := cursorOf(m.t, m.rig.database, "INFRA")
		info := m.rig.consumerInfo()
		behind := fmt.Sprintf("INFRA's cursor is %s, behind %s's store %s (%s) at %d", c, d.name, s.name, s.id, s.seq)
		if len(m.rig.clock.Armed()) == 0 {
			if _, quiet := m.rig.quiet(); quiet {
				switch {
				case c.readOwed && c.readHolder == nil && nexts < 3 && m.failedReadUnheld():
					nexts++
					events := m.commit(s, 1)
					m.record("end: %s publishes %s, the project's next message, which the failed read that no message holds waits for", d.name, span(s, events))
					m.publish(s, false, events...)
					continue
				case !c.readOwed:
					m.fail(index, 2, "%s; it owes no read, and no message or read of INFRA is pending: nothing brings it up. INFRA's whole reads: %s", behind, m.readList())
				case c.readHolder != nil:
					m.fail(index, 2, "%s; it names the message at stream sequence %d as the owed read's holder, and no message of INFRA is pending: that holder never makes the read. INFRA's whole reads: %s",
						behind, *c.readHolder, m.readList())
				case c.readOwed && c.readHolder == nil && m.failedReadUnheld():
					m.fail(index, 2, "%s; it owes a read that no message holds, and its last read failed or a holder was released, but %d next messages of the daemon did not bring the cursor up. INFRA's whole reads: %s",
						behind, nexts, m.readList())
				default:
					m.fail(index, 2, "%s; it owes a read that no message holds, though its last read was good and no holder went back %d times. INFRA's whole reads: %s",
						behind, stateMaxHolds, m.readList())
				}
			}
		}
		m.fail(index, 2, "%s %s after the intake's clock moved past ReadRetryAfter; the durable is %+v. INFRA's whole reads: %s",
			behind, readRuleCatchUp, info, m.readList())
	}
}

// intakeIdle reports whether the running intake has no whole read of INFRA in flight, no call that
// callRead queued for INFRA's owed read (waitingCounts.calling) and no message of INFRA waiting on
// its runner.
func (m *readRuleModel) intakeIdle() bool {
	in := m.rig.intake
	if in.readsNow("INFRA") {
		return false
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	return !in.waiting.calling["INFRA"] && in.waiting.projects["INFRA"] == 0
}

// checkIdleCursor is invariant 2's cheap form, checked after each step once the rig is quiet
// (settle): where the intake is idle - no message of INFRA pending, in hand or parked, no whole
// read in flight and no call that callRead queued for one (intakeIdle) - a cursor that owes no read
// must hold a store and be at the newest message of it that the stream delivered (published). A
// cursor that follows the setting's URL and holds no store takes no message (outcomeNoStore) and
// calls for no read, and one behind a delivered message of its store calls for none either, so the
// project, quiet from here, would stay behind with nothing to bring it up. A cursor that follows no
// URL (a write's reset) is read at the next message, settings change or take-over. The quiet rig
// tells the three states apart: work in flight, a burst's held read landing and the messages it
// held back judged after it among it, is what settle waited out; a message parked to come back on
// the rig's clock, which keeps the intake from being idle until the clock moves past its delay, is
// held for redelivery, and the check is not made then; and otherwise the intake is idle, and the
// check is made. Nothing moves the rig's clock or delivers a message from settle's quiet on, so an
// intake that is not idle then, or whose durable's ack floor moves while the cursor is read, fails
// the test, not the invariant: the rig let something run that settle did not wait out.
func (m *readRuleModel) checkIdleCursor(index int) {
	var floor uint64
	idle := func() bool {
		info := m.rig.consumerInfo()
		floor = info.AckFloor.Stream
		return info.NumPending == 0 && info.NumAckPending == 0 && m.intakeIdle()
	}
	if len(m.rig.parked()) > 0 {
		return
	}
	if !idle() {
		m.t.Fatalf("the rig was quiet with no message parked, and the intake is not idle since, though nothing moved its clock: %+v", m.rig.state())
	}
	seen := floor
	// unmoved fails the test as the check above does where the intake is not idle any more, or the
	// durable's ack floor moved, once the cursor has been read: the cursor read is then not the
	// state of an idle intake.
	unmoved := func() {
		if !idle() || floor != seen {
			m.t.Fatalf("the rig was quiet with no message parked, and the intake is not idle, or the durable's ack floor moved from %d to %d, while INFRA's cursor was read, though nothing moved its clock: %+v",
				seen, floor, m.rig.state())
		}
	}
	c := cursorOf(m.t, m.rig.database, "INFRA")
	if c.readOwed {
		return
	}
	if c.stateID == nil {
		var stateURL string
		if err := m.rig.database.Pool.QueryRow(context.Background(),
			`select state_url from legion_event_cursors where project = 'INFRA'`).Scan(&stateURL); err != nil {
			m.t.Fatalf("read the URL INFRA's cursor follows: %v", err)
		}
		// A cursor that follows no daemon, a write's reset or a delete's, is read at the next
		// message, settings change or take-over. The project's source is the setting's URL, or the
		// bus where INFRA names no address.
		identity := m.setting.fake.URL
		if !m.addressed {
			identity = BusIdentity
		}
		if stateURL != identity {
			return
		}
		unmoved()
		m.fail(index, 2, "the intake is idle, and INFRA's cursor is %s: it follows %s, holds no store and owes no read, so no message of the daemon is applied and none calls for a read. INFRA's whole reads: %s",
			c, identity, m.readList())
	}
	if c.lastSeq == nil {
		return
	}
	for _, s := range m.stores {
		if s.id != *c.stateID || s.published <= int(*c.lastSeq) {
			continue
		}
		unmoved()
		m.fail(index, 2, "the intake is idle, and INFRA's cursor is %s: it owes no read, though the stream delivered %s's messages through %d, past the cursor. A project quiet from here stays behind. INFRA's whole reads: %s",
			c, s.name, s.published, m.readList())
	}
}

// failedReadUnheld reports whether R3's exception can hold of a cursor that owes a read no message
// holds, for the read owed now only: INFRA's last whole read failed, or a holder went back
// stateMaxHolds times (releasedLine) after the last whole read was logged (wholeReadLine).
func (m *readRuleModel) failedReadUnheld() bool {
	released := false
	for line := range strings.Lines(m.rig.logs.String()) {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil {
			continue
		}
		switch record["msg"] {
		case releasedLine:
			released = true
		case wholeReadLine:
			released = false
		}
	}
	reads := m.reads(0)
	return (len(reads) > 0 && !reads[len(reads)-1].ok) || released
}

// checkValues fails invariant 1 when INFRA-1's phase took a value no daemon committed, or one of a
// store that no URL ever served behind INFRA's setting. It reads only the observations made since
// the step before (valuesRead, the newest observation's id it checked; INFRA's observations are
// written one transaction at a time, on its runner), so it checks each value once, at the first
// step that finds it: the values the model knows and the stores behind the setting only grow, so a
// later step would find of that value what the first found.
func (m *readRuleModel) checkValues(index int) {
	rows, err := m.rig.database.Pool.Query(context.Background(), `
		select id, value::text from legion_observations
		where project = 'INFRA' and issue_key = 'INFRA-1' and field = $1 and id > $2 order by id
	`, FieldPhase, m.valuesRead)
	if err != nil {
		m.t.Fatalf("read the history of INFRA-1/%s: %v", FieldPhase, err)
	}
	type observation struct {
		id  int64
		raw string
	}
	observed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (observation, error) {
		var o observation
		return o, row.Scan(&o.id, &o.raw)
	})
	if err != nil {
		m.t.Fatalf("read the history of INFRA-1/%s: %v", FieldPhase, err)
	}
	for _, o := range observed {
		m.valuesRead = o.id
		raw := o.raw
		value := JSONString([]byte(raw))
		s, known := m.values[value]
		switch {
		case !known:
			m.fail(index, 1, "INFRA-1's phase took %s, a value no daemon committed; its history is %v", raw, history(m.t, m.rig.database, "INFRA", "INFRA-1", FieldPhase))
		case !m.behind[s]:
			m.fail(index, 1, "INFRA-1's phase took %s, an event of store %s, which no URL ever served behind INFRA's setting; its history is %v",
				raw, s.name, history(m.t, m.rig.database, "INFRA", "INFRA-1", FieldPhase))
		}
	}
}

// checkHandBacks checks cursor transitions in commit order and pairs each owed update with the
// pgx trace of its bound count. The trigger includes unchanged updates, so a repeated count is
// detected even when an earlier refused hand-back left an unlogged cursor transition.
func (m *readRuleModel) checkHandBacks(index int) {
	m.rig.drained("INFRA")
	m.rig.drained(crowdedKey("INFRA"))
	h := &m.handBacks
	added := m.rig.logs.String()[h.read:]
	added = added[:strings.LastIndexByte(added, '\n')+1]
	h.read += len(added)
	for line := range strings.Lines(added) {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil {
			continue
		}
		switch record["msg"] {
		case heldLine:
			if count, _ := record["handBack"].(float64); count > stateMaxHolds {
				m.fail(index, 3, "hand-back %v exceeds %d: %s", count, stateMaxHolds, strings.TrimSpace(line))
			}
		case releasedLine:
			if count, _ := record["handBacks"].(float64); count > stateMaxHolds {
				m.fail(index, 3, "release after %v hand-backs exceeds %d: %s", count, stateMaxHolds, strings.TrimSpace(line))
			}
		}
	}
	for _, change := range m.holdDecisions() {
		h.change = change.id
		if change.owe {
			m.trace.mu.Lock()
			state := m.trace.conns[uint32(change.pid)]
			if m.trace.err != nil || state == nil || len(state.ready) == 0 {
				err := m.trace.err
				m.trace.mu.Unlock()
				m.fail(index, 3, "cannot pair cursor update %d on backend %d with a committed owe trace: %v", change.id, change.pid, err)
			}
			stmt := state.ready[0]
			state.ready = state.ready[1:]
			if stmt.counted {
				m.trace.counted++
			}
			m.trace.mu.Unlock()
			if stmt.counted {
				want := 1
				if change.oldHolder == change.holder {
					want = change.oldHolds + 1
				}
				if change.holder == 0 || stmt.count != change.holds || change.holds != want || change.holds > stateMaxHolds {
					m.fail(index, 3, "owed hand-back count %d moved cursor from (%d,%d) to (%d,%d), want count %d",
						stmt.count, change.oldHolder, change.oldHolds, change.holder, change.holds, want)
				}
			}
		}
		if change.oldHolder != 0 && change.oldHolder != change.holder {
			h.ended[change.oldHolder] = change.holder != 0 || change.oldHolds >= stateMaxHolds ||
				change.goodRead || slices.Contains(change.released, change.oldHolder)
		}
		if change.holder != 0 && (change.oldHolder != change.holder || change.oldHolds != change.holds) {
			if before, held := h.last[change.holder]; held && change.holds <= before && !h.ended[change.holder] {
				m.fail(index, 3, "the cursor counted the hold of message %d as hand-back %d after %d without ending it",
					change.holder, change.holds, before)
			}
			h.last[change.holder], h.ended[change.holder] = change.holds, false
		}
		h.holder, h.holds = change.holder, change.holds
	}
	m.trace.mu.Lock()
	var pending int
	for _, state := range m.trace.conns {
		pending += len(state.ready) + len(state.pending)
	}
	traceErr := m.trace.err
	m.trace.mu.Unlock()
	if traceErr != nil || pending != 0 {
		m.fail(index, 3, "cannot account for %d owed statements in the trace: %v", pending, traceErr)
	}
}

type holdDecision struct {
	id, pid, oldHolder, holder int64
	oldHolds, holds            int
	owe, goodRead              bool
	released                   []int64
}

func (m *readRuleModel) holdDecisions() []holdDecision {
	rows, err := m.rig.database.Pool.Query(context.Background(), `
		select d.id, d.pid, coalesce(d.old_holder, 0), d.old_holds, coalesce(d.holder, 0), d.holds,
			d.is_owe, d.released, exists(select 1 from read_rule_good_reads r where r.xact = d.xact)
		from read_rule_decisions d where d.id > $1 order by d.id
	`, m.handBacks.change)
	if err != nil {
		m.t.Fatalf("read hold decisions: %v", err)
	}
	decisions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (holdDecision, error) {
		var d holdDecision
		return d, row.Scan(&d.id, &d.pid, &d.oldHolder, &d.oldHolds, &d.holder, &d.holds, &d.owe, &d.released, &d.goodRead)
	})
	if err != nil {
		m.t.Fatalf("read hold decisions: %v", err)
	}
	return decisions
}

// readRuleRead is one whole read of INFRA: its legion_reads row and its start on the intake's
// clock (readStartsTrigger), nil where none was recorded beside the row.
type readRuleRead struct {
	id      int64
	reason  string
	ok      bool
	at      time.Time
	started *time.Time
}

func (r readRuleRead) String() string {
	started := "none"
	if r.started != nil {
		started = r.started.Format("15:04:05.000")
	}
	return fmt.Sprintf("{%d %s ok=%v started=%s at=%s}", r.id, r.reason, r.ok, started, r.at.Format("15:04:05.000"))
}

// reads is INFRA's whole reads recorded after the one whose legion_reads id is after (0 for every
// read), oldest first, each with its start (readStartsTrigger).
func (m *readRuleModel) reads(after int64) []readRuleRead {
	rows, err := m.rig.database.Pool.Query(context.Background(), `
		select r.id, r.reason, r.ok, r.read_at, s.started
		from legion_reads r
		left join lateral (select started from read_rule_read_starts where read_id = r.id order by id desc limit 1) s on true
		where r.project = 'INFRA' and r.kind = $1 and r.id > $2
		order by r.id
	`, readKindRead, after)
	if err != nil {
		m.t.Fatalf("read INFRA's whole reads: %v", err)
	}
	defer rows.Close()
	var reads []readRuleRead
	for rows.Next() {
		var read readRuleRead
		var reason *string
		if err := rows.Scan(&read.id, &reason, &read.ok, &read.at, &read.started); err != nil {
			m.t.Fatalf("scan INFRA's whole reads: %v", err)
		}
		if reason != nil {
			read.reason = *reason
		}
		reads = append(reads, read)
	}
	if err := rows.Err(); err != nil {
		m.t.Fatalf("read INFRA's whole reads: %v", err)
	}
	return reads
}

// readList is INFRA's whole reads as a failure names them.
func (m *readRuleModel) readList() string {
	return fmt.Sprint(m.reads(0))
}

// checkReadsApart fails invariant 4 when two consecutive whole reads of INFRA started less than
// ReadRetryAfter apart, whatever their reasons: a starting read and the read right after a good
// starting read included (read-rule-cases v11, rule 4). It reads only the reads recorded since the
// step before, each against the one before it, the newest of an earlier step's carried in
// lastRead: INFRA's reads are recorded one at a time, on its runner, each with its start in the
// same transaction (readStartsTrigger), so a read's start does not change once it is read.
func (m *readRuleModel) checkReadsApart(index int) {
	var after int64
	if m.lastRead != nil {
		after = m.lastRead.id
	}
	for _, later := range m.reads(after) {
		earlier := m.lastRead
		m.lastRead = &later
		if earlier == nil {
			continue
		}
		if earlier.started == nil || later.started == nil {
			m.fail(index, 4, "whole read %v or %v records no start; INFRA's whole reads: %v", *earlier, later, m.reads(0))
		}
		if apart := later.started.Sub(*earlier.started); apart < ReadRetryAfter {
			m.fail(index, 4, "whole read %v started %s after %v, want at least %s; INFRA's whole reads: %v", later, apart, *earlier, ReadRetryAfter, m.reads(0))
		}
	}
}

// fail fails the sequence at step index on invariant, naming the seed, the invariant, every step
// drawn so far and how to run the sequence alone (alone), and printing the intake's log lines.
func (m *readRuleModel) fail(index, invariant int, format string, args ...any) {
	m.t.Helper()
	m.failed = true
	m.t.Fatalf("seed %d, step %d of %d: invariant %d (%s) fails: %s\nreproduce it alone with %s\n%s\nthe intake's log:\n%s",
		m.seed, index, m.total, invariant, readRuleInvariants[invariant], fmt.Sprintf(format, args...), m.alone(), m.stepList(), m.logDigest())
}

// alone is how to run the sequence alone. A seed that a variable names draws the held starting
// read's steps (heldStartStep), as a fixed row with heldStarts on does, and a fixed row with
// heldStarts off does not, so such a row runs alone by its subtest's name, with its steps and no
// seed variable set.
func (m *readRuleModel) alone() string {
	if m.heldRandom != nil {
		return fmt.Sprintf("LEGION_READ_RULE_SEED=%d LEGION_READ_RULE_STEPS=%d", m.seed, m.total)
	}
	return fmt.Sprintf("-run '^%s$' with LEGION_READ_RULE_STEPS=%d and neither LEGION_READ_RULE_SEED nor LEGION_READ_RULE_SEEDS set",
		m.t.Name(), m.total)
}

// stepList is the steps drawn so far, one line each.
func (m *readRuleModel) stepList() string {
	var list strings.Builder
	list.WriteString("steps:")
	for index, step := range m.steps {
		fmt.Fprintf(&list, "\n  %d: %s", index, step)
		if index < len(m.took) {
			fmt.Fprintf(&list, " [%s]", m.took[index].Round(10*time.Millisecond))
		}
	}
	return list.String()
}

// logDigest is every line the rig's intakes wrote to the rig's own logger (Intake.log), without
// its time and level. The durable under an intake (delivery.HeldDurable) takes slog.Default() as
// it is built, so its hold, take-over and stop lines are not here: they go where the process's
// default logger points, as they do in a program, where they went to the rig's buffer while the
// rig replaced that default.
func (m *readRuleModel) logDigest() string {
	var digest strings.Builder
	for line := range strings.Lines(m.rig.logs.String()) {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil {
			continue
		}
		delete(record, "time")
		delete(record, "level")
		message, _ := record["msg"].(string)
		delete(record, "msg")
		encoded, _ := json.Marshal(record)
		fmt.Fprintf(&digest, "  %s %s\n", strings.TrimPrefix(message, "legion intake: "), encoded)
	}
	return digest.String()
}

// TestAHandBackLoggedAfterItsRedelivery holds delivery 1's log line until delivery 2's line is
// written, then checks that the oracle accepts the cursor's committed hand-back order.
func TestAHandBackLoggedAfterItsRedelivery(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	hold := holdHeldLine(rig)
	m := newReadRuleModelOn(t, readRuleRow{steps: 1}, rig)
	// Registered after the rig's stop, so it runs before it: a held line is let go before the stop
	// waits for the delivery that logs it.
	t.Cleanup(hold.letGo)

	b := m.newDaemon(m.newStore(false, 9))
	m.record("write naming another daemon %s in store %s at %d, whose wake reads it", b.name, b.store.name, b.store.seq)
	m.write(b)
	m.idleAfterWake()
	c := m.newDaemon(m.newStore(false, 9))
	m.record("write naming another daemon %s in store %s at %d inside the minute of %s's read, so its starting read is not due",
		c.name, c.store.name, c.store.seq, b.name)
	m.write(c)
	m.idleAfterWake()
	if served := c.fake.served(); b.fake.served() != 1 || served != 0 {
		t.Fatalf("the writes' wakes read %s %d times and %s %d times, want once and none: %s's starting read is due ReadRetryAfter after %s's\n%s",
			b.name, b.fake.served(), c.name, served, c.name, b.name, m.logDigest())
	}

	// The starting read and B's read each published a snapshot request on the stream, which the
	// rig's last message (lastStreamSeq) does not count, and C's starting read is not due, so no
	// read publishes one before C's first message: it is stored at nextStreamSeq.
	first := m.rig.nextStreamSeq()
	hold.seq.Store(first)
	m.record("%s publishes %d messages, the heldLine of the first one's first delivery held until its second delivery logs one",
		c.name, stateMaxWaiting)
	for range stateMaxWaiting {
		m.publish(c.store, false, m.commit(c.store, 1)...)
	}
	// The wait ends where the message is acknowledged instead: no hand-back of it is then held.
	held := testwait.Until(t, fmt.Sprintf("the heldLine of the first delivery of the message at stream sequence %d to be held", first),
		func() (bool, bool) {
			select {
			case <-hold.held:
				return true, true
			default:
				return false, m.rig.consumerInfo().AckFloor.Stream >= first
			}
		})
	_, parked := m.rig.parked()[first]
	if !held || !parked {
		t.Fatalf("the message at stream sequence %d logged no hand-back to hold (held %t), or one the rig holds no parked hand-back of: %v\n%s",
			first, held, m.rig.parked(), m.logDigest())
	}
	testwait.Until(t, fmt.Sprintf("every message delivered and %d of INFRA's waiting on its runner, the held one included", stateMaxWaiting),
		func() (string, bool) {
			info, stored, waiting := m.rig.consumerInfo(), m.rig.lastStreamSeq(), m.rig.waitingOn("INFRA")
			read := fmt.Sprintf("%d not delivered, delivered through stream sequence %d of %d stored, %d waiting on INFRA's runner",
				info.NumPending, info.Delivered.Stream, stored, waiting)
			return read, info.NumPending == 0 && info.Delivered.Stream >= stored && waiting >= stateMaxWaiting
		})
	m.rig.clock.advance(ReadRetryAfter + time.Second)
	testwait.Receive(t, "the second delivery's held line", hold.released)
	m.settle()
	var lines []string
	for _, record := range m.rig.logRecords(heldLine) {
		if record["streamSeq"] == float64(first) {
			lines = append(lines, fmt.Sprintf("delivery %v hand-back %v", record["delivery"], record["handBack"]))
		}
	}
	if want := []string{"delivery 2 hand-back 2", "delivery 1 hand-back 1"}; !slices.Equal(lines, want) {
		t.Fatalf("the message's lines are %q, want %q", lines, want)
	}
	var counts []int
	for _, decision := range m.holdDecisions() {
		if decision.owe && decision.holder == int64(first) {
			counts = append(counts, decision.holds)
		}
	}
	if want := []int{1, 2}; !slices.Equal(counts, want) {
		t.Fatalf("the committed cursor counts are %v, want %v", counts, want)
	}
	m.checkHandBacks(0)
	m.trace.mu.Lock()
	counted := m.trace.counted
	m.trace.mu.Unlock()
	if counted < 2 {
		t.Fatalf("only %d hand-back decisions were matched, want at least 2", counted)
	}
}

// heldLineHold is a handler of the rig's log in front of the rig's own (holdHeldLine): it holds the
// heldLine of the first delivery of the message at stream sequence seq until that message's second
// delivery has logged its own heldLine (released), or until the test lets it go (letGo), and closes
// held once it holds the line. deliver logs heldLine on the delivery's own goroutine once
// handBackAfter has parked the message, so the line it holds is of a hand-back made, by a delivery
// that has not returned. Every other record goes straight to the rig's handler.
type heldLineHold struct {
	slog.Handler
	seq      atomic.Uint64
	held     chan struct{}
	released chan struct{}
	gone     chan struct{}
	hold     func()
	release  func()
	letGo    func()
}

// holdHeldLine puts a heldLineHold in front of rig's log for every intake the rig starts from here
// on. It holds no line until its seq is set.
func holdHeldLine(rig *intakeRig) *heldLineHold {
	h := &heldLineHold{Handler: rig.logger.Handler(), held: make(chan struct{}), released: make(chan struct{}), gone: make(chan struct{})}
	h.hold = sync.OnceFunc(func() {
		close(h.held)
		select {
		case <-h.released:
		case <-h.gone:
		}
	})
	h.release = sync.OnceFunc(func() { close(h.released) })
	h.letGo = sync.OnceFunc(func() { close(h.gone) })
	rig.logger = slog.New(h)
	return h
}

func (h *heldLineHold) Handle(ctx context.Context, record slog.Record) error {
	var seq, delivery uint64
	if record.Message == heldLine {
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "streamSeq":
				seq = logCount(attr.Value)
			case "delivery":
				delivery = logCount(attr.Value)
			}
			return true
		})
	}
	switch {
	case seq == 0 || seq != h.seq.Load():
	case delivery == 1:
		h.hold()
	case delivery == 2:
		defer h.release()
	}
	return h.Handler.Handle(ctx, record)
}

// logCount is a count a log record carries as a signed or an unsigned integer, and 0 for any other
// value.
func logCount(value slog.Value) uint64 {
	switch value.Kind() {
	case slog.KindInt64:
		return uint64(value.Int64())
	case slog.KindUint64:
		return value.Uint64()
	}
	return 0
}

// TestARefusedHandBackCannotPayForARepeatedCount holds the oracle to a refused decision,
// followed by a new hold and a defective redelivery that repeats its count.
func TestARefusedHandBackCannotPayForARepeatedCount(t *testing.T) {
	const child = "LEGION_HOLD_TRACE_CHILD"
	if os.Getenv(child) != "1" {
		out, stderr, err := testwait.RunChild(t, os.Args[0], 2*time.Minute,
			"^TestARefusedHandBackCannotPayForARepeatedCount$", child+"=1")
		if err == nil || !strings.Contains(out, "owed hand-back count 1 moved cursor from (42,1) to (42,1)") {
			t.Fatalf("child did not reject the repeated count: %v\n%s\n%s", err, out, stderr)
		}
		return
	}
	m := newReadRuleModel(t, readRuleRow{steps: 1})
	m.settle()
	back := readAnswer{back: time.Second, hold: true, holds: 1}
	if err := owe(t.Context(), m.tracePool, "INFRA", back, 42); err != nil {
		t.Fatal(err)
	}
	// A write of another URL releases the original hold in its own transaction.
	tx, err := m.rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := resetCursor(t.Context(), tx, "INFRA", m.setting.fake.URL, "https://another-daemon.invalid"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := owe(t.Context(), m.tracePool, "INFRA", back, 42); err != nil {
		t.Fatal(err)
	}
	back.hold = false
	if err := owe(t.Context(), m.tracePool, "INFRA", back, 42); err != nil {
		t.Fatal(err)
	}
	m.checkHandBacks(0)
	t.Fatal("the oracle accepted the repeated hand-back")
}

// TestHoldDecisionTraceDiscardsRolledBackStatements checks that an aborted owe does not shift the
// next committed decision's pairing.
func TestHoldDecisionTraceDiscardsRolledBackStatements(t *testing.T) {
	m := newReadRuleModel(t, readRuleRow{steps: 1})
	m.settle()
	back := readAnswer{back: time.Second, hold: true, holds: 1}
	conn, err := m.tracePool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	pid := conn.Conn().PgConn().PID()
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := owe(t.Context(), tx, "INFRA", back, 42); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	tx, err = conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := owe(t.Context(), tx, "INFRA", back, 42); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	back.hold, back.holds = false, 2
	if err := owe(t.Context(), conn, "INFRA", back, 42); err != nil {
		t.Fatal(err)
	}
	var matched int
	if err := m.rig.database.Pool.QueryRow(t.Context(), `
		select count(*) from read_rule_decisions
		where pid = $1 and is_owe and position('set read_reasons = read_reasons ||' in query_text) > 0
	`, pid).Scan(&matched); err != nil {
		t.Fatal(err)
	}
	if matched != 2 {
		t.Fatalf("backend %d recorded %d committed owed UPDATE texts, want 2", pid, matched)
	}
	m.checkHandBacks(0)
	m.trace.mu.Lock()
	counted := m.trace.counted
	state := m.trace.conns[pid]
	if state == nil {
		m.trace.mu.Unlock()
		t.Fatalf("backend %d has no trace", pid)
	}
	begins, commits, rollbacks := state.begins, state.commits, state.rollbacks
	m.trace.mu.Unlock()
	if counted != 2 || begins < 2 || commits < 1 || rollbacks < 1 {
		t.Fatalf("matched %d committed hand-backs; traced begin=%d commit=%d rollback=%d, want 2, >=2, >=1, >=1",
			counted, begins, commits, rollbacks)
	}
	t.Logf("backend %d: current_query recorded %d committed owed UPDATEs; pgx traced begin=%d commit=%d rollback=%d; paired=%d",
		pid, matched, begins, commits, rollbacks, counted)
}

// ambiguousCommitTrace simulates losing the COMMIT answer after PostgreSQL committed it. The real
// connection still receives the answer; only the oracle's query-end callback sees the injected
// error. The test confirms the cursor update committed and that the tracer refuses to pair it.
type ambiguousCommitTrace struct {
	trace    *holdDecisionTrace
	armed    atomic.Bool
	injected atomic.Bool
}

func (tr *ambiguousCommitTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return tr.trace.TraceQueryStart(ctx, conn, data)
}

func (tr *ambiguousCommitTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	stmt, ok := ctx.Value(holdTraceKey{}).(holdTraceStatement)
	if ok && stmt.kind == "commit" && data.Err == nil && tr.armed.CompareAndSwap(true, false) {
		tr.injected.Store(true)
		data.Err = fmt.Errorf("injected loss of COMMIT answer")
	}
	tr.trace.TraceQueryEnd(ctx, conn, data)
}

func TestHoldDecisionTraceRefusesAnAmbiguousCommit(t *testing.T) {
	t.Parallel()
	m := newReadRuleModel(t, readRuleRow{steps: 1})
	m.settle()
	m.checkHandBacks(0)

	injection := &ambiguousCommitTrace{trace: m.trace}
	pool := storetest.Traced(t, m.rig.database.Pool, injection, nil)
	conn, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	pid := conn.Conn().PgConn().PID()
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := owe(t.Context(), tx, "INFRA", readAnswer{back: time.Second, hold: true, holds: 1}, 42); err != nil {
		t.Fatal(err)
	}
	injection.armed.Store(true)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !injection.injected.Load() {
		t.Fatal("the COMMIT did not reach the injected query-end callback")
	}
	var committed int
	if err := m.rig.database.Pool.QueryRow(t.Context(),
		`select count(*) from read_rule_decisions where pid = $1 and is_owe`, pid).Scan(&committed); err != nil {
		t.Fatal(err)
	}
	if committed != 1 {
		t.Fatalf("the database recorded %d owed updates, want one committed before the simulated lost answer", committed)
	}
	m.trace.mu.Lock()
	traceErr := m.trace.err
	state := m.trace.conns[pid]
	var ready int
	if state != nil {
		ready = len(state.ready)
	}
	m.trace.mu.Unlock()
	if traceErr == nil || !strings.Contains(traceErr.Error(), "cannot pair decisions after commit: injected loss of COMMIT answer") || ready != 0 {
		t.Fatalf("after the ambiguous COMMIT the tracer reports %v and %d ready decisions, want a pairing error and none ready", traceErr, ready)
	}
}
