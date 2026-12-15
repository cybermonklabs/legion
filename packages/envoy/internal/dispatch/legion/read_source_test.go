package legion

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// snapshotAnswer is what the daemon a test stands in for answers one snapshot request with: the
// messages of its answer, in order, or none to answer nothing.
type snapshotAnswer func(snapshotRequestSeen) []map[string]any

// snapshotDaemons is the rig's snapshot responder (answerSnapshots) answering each project as the
// test last set it (answer): a project it names no answer for, or nil, is one whose daemon answers
// no request, as a daemon of an earlier release does.
type snapshotDaemons struct {
	mu      sync.Mutex
	answers map[string]snapshotAnswer
	taken   func() []snapshotRequestSeen
}

// snapshotDaemons starts the rig's responder (answerSnapshots), answering no project until the test
// names its answer. Start it before the intake whose reads it answers.
func (r *intakeRig) snapshotDaemons() *snapshotDaemons {
	r.t.Helper()
	d := &snapshotDaemons{answers: map[string]snapshotAnswer{}}
	d.taken = r.answerSnapshots(func(request snapshotRequestSeen) []map[string]any {
		d.mu.Lock()
		answer := d.answers[request.project]
		d.mu.Unlock()
		if answer == nil {
			return nil
		}
		return answer(request)
	})
	return d
}

// answer has the daemon of project answer each request from here on with answer, nil for none.
func (d *snapshotDaemons) answer(project string, answer snapshotAnswer) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.answers[project] = answer
}

// requestsOf is the snapshot requests of project the responder took, in the order taken.
func (d *snapshotDaemons) requestsOf(project string) []snapshotRequestSeen {
	return slices.DeleteFunc(d.taken(), func(request snapshotRequestSeen) bool { return request.project != project })
}

// wholeAnswer is a daemon's whole answer of state, a state document at seq of the rig's store and
// run, in parts body parts after part 0. It cuts the pieces now, on the test's goroutine.
func wholeAnswer(t *testing.T, state string, seq, parts int) snapshotAnswer {
	t.Helper()
	pieces := gzipPieces(t, strings.NewReader(state), parts)
	return func(request snapshotRequestSeen) []map[string]any {
		return append([]map[string]any{partZero(request, rigRun)}, bodyMessages(request, rigRun, pieces, len(state), seq)...)
	}
}

// partsAnswer is a daemon's answer of state, a state document at seq of the rig's store and run,
// cut into parts body pieces naming a body of size bytes (the state's own length for 0), its
// messages published in the order order numbers them, 0 for part 0 and n for body part n: a number
// named twice is one message the stream delivers a second time, with the same payload. It cuts the
// pieces now, on the test's goroutine.
func partsAnswer(t *testing.T, state string, seq, parts, size int, order ...int) snapshotAnswer {
	t.Helper()
	if size == 0 {
		size = len(state)
	}
	pieces := gzipPieces(t, strings.NewReader(state), parts)
	return func(request snapshotRequestSeen) []map[string]any {
		all := append([]map[string]any{partZero(request, rigRun)}, bodyMessages(request, rigRun, pieces, size, seq)...)
		messages := make([]map[string]any, 0, len(order))
		for _, number := range order {
			messages = append(messages, all[number])
		}
		return messages
	}
}

// awaitWholeReadsOf waits for want whole reads of project to be recorded, and answers every one
// recorded by then, oldest first.
func (r *intakeRig) awaitWholeReadsOf(project string, want int) []readRecord {
	r.t.Helper()
	var reads []readRecord
	r.waitFor(30*time.Second, func() bool {
		reads = wholeReadsOf(r.t, r.database, project)
		return len(reads) >= want
	}, func() string { return fmt.Sprintf("%s's whole reads are %v, want %d", project, reads, want) })
	return reads
}

// wholeReadLinesOf is every whole read line (wholeReadLine) the rig's intakes logged of project, in
// order, once want of them are logged.
func (r *intakeRig) wholeReadLinesOf(project string, want int) []map[string]any {
	r.t.Helper()
	var lines []map[string]any
	r.waitFor(10*time.Second, func() bool {
		lines = slices.DeleteFunc(r.logRecords(wholeReadLine), func(line map[string]any) bool { return line["project"] != project })
		return len(lines) >= want
	}, func() string { return fmt.Sprintf("%s's whole read lines are %v, want %d", project, lines, want) })
	return lines
}

// settingOf is project's setting, typed or retired, and whether it has one.
func settingOf(t *testing.T, database *store.Store, project string) (Settings, bool) {
	t.Helper()
	setting, err := GetSettings(t.Context(), database.Pool, project)
	if errors.Is(err, ErrNoSettings) {
		return Settings{}, false
	}
	if err != nil {
		t.Fatalf("read the Legion setting of %s: %v", project, err)
	}
	return setting, true
}

// retiredAt is when project's address retired, nil for a typed address and for none.
func retiredAt(t *testing.T, database *store.Store, project string) *time.Time {
	t.Helper()
	setting, _ := settingOf(t, database, project)
	return setting.RetiredAt
}

// getAnswersNull reports whether the setting's GET of project answers null: it has no address, or
// a retired one.
func getAnswersNull(t *testing.T, database *store.Store, project string) bool {
	t.Helper()
	setting, found := settingOf(t, database, project)
	return !found || setting.RetiredAt != nil
}

// isConfigured reports whether a reader of what the intake records takes project as configured
// (ReadSourceOf).
func isConfigured(t *testing.T, database *store.Store, project string) bool {
	t.Helper()
	_, err := ReadSourceOf(t.Context(), database.Pool, project)
	if err != nil && !errors.Is(err, ErrNoSettings) {
		t.Fatalf("read the Legion read source of %s: %v", project, err)
	}
	return err == nil
}

// storedRows is project's legion_observations as "<issue>/<field>=<value>", in the order they were
// written.
func storedRows(t *testing.T, database *store.Store, project string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select issue_key || '/' || field || '=' || value::text from legion_observations where project = $1 order by id
	`, project)
	if err != nil {
		t.Fatalf("read the observations of %s: %v", project, err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the observations of %s: %v", project, err)
	}
	return stored
}

// requireFailedWith fails unless read is a failed read whose error names each of wants.
func requireFailedWith(t *testing.T, what string, read readRecord, wants ...error) {
	t.Helper()
	if read.ok || read.error == nil {
		t.Fatalf("%s: the read is %s, want a failed read naming %v", what, read, wants)
	}
	for _, want := range wants {
		if !strings.Contains(*read.error, want.Error()) {
			t.Errorf("%s: the read is %s, want its error to name %q", what, read, want)
		}
	}
}

// TestAStateMessageOfAProjectWithNoSettingIsRecordedFromItsSnapshot: R1. OSSV is a Dispatch
// project with no address, whose daemon answers the snapshot request. Its first state message makes
// the starting read, which asks the daemon for a snapshot (at 10, planning) and records it, with
// no setting written: the cursor follows the bus (BusIdentity), the message's own move (11,
// implementing) is applied after it, and so is the next one (12, testing). Readers take OSSV as
// configured, and its setting's GET still answers null: no address was typed.
func TestAStateMessageOfAProjectWithNoSettingIsRecordedFromItsSnapshot(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	rig.acceptBound = 20 * time.Second
	seedProject(t, rig.database, "OSSV")
	daemons := rig.snapshotDaemons()
	daemons.answer("OSSV", wholeAnswer(t, daemonState("OSSV", 10, planning("OSSV")), 10, 2))
	rig.start()
	rig.publish("OSSV", change(11, "OSSV-1", moved("phase", "implementing")))
	rig.settled()
	rig.publish("OSSV", change(12, "OSSV-1", moved("phase", "testing")))
	rig.settled()

	reads := wholeReadsOf(t, rig.database, "OSSV")
	if len(reads) != 1 {
		t.Fatalf("OSSV's whole reads are %v, want its starting read alone", reads)
	}
	requireWholeRead(t, reads[0], ReadReasonStart, true)
	if line := rig.wholeReadLinesOf("OSSV", 1)[0]; line["transport"] != transportSnapshot || line["ok"] != true {
		t.Errorf("OSSV's starting read line = %v, want a good read of transport %s", line, transportSnapshot)
	}
	if requests := daemons.requestsOf("OSSV"); len(requests) != 1 {
		t.Errorf("OSSV's daemon took %d snapshot requests, want the starting read's one", len(requests))
	}
	if c := cursorOf(t, rig.database, "OSSV"); c.stateURL != BusIdentity || c.stateID == nil || *c.stateID != rigStateID || c.lastSeq == nil || *c.lastSeq != 12 {
		t.Errorf("OSSV's cursor is %s, want it to follow %q in the rig's store at 12", c, BusIdentity)
	}
	if got, want := history(t, rig.database, "OSSV", "OSSV-1", FieldPhase), []string{`"planning"`, `"implementing"`, `"testing"`}; !slices.Equal(got, want) {
		t.Errorf("OSSV-1's phase history is %v, want %v", got, want)
	}
	if _, err := GetSettings(t.Context(), rig.database.Pool, "OSSV"); !errors.Is(err, ErrNoSettings) {
		t.Errorf("OSSV's setting reads %v, want none: no setting was written", err)
	}
	if source, err := ReadSourceOf(t.Context(), rig.database.Pool, "OSSV"); err != nil || source.StateURL != "" || source.Identity() != BusIdentity {
		t.Errorf("OSSV's read source is %+v (%v), want it configured, with no address, following the bus", source, err)
	}
}

// TestAMessageWhoseSnapshotNoDaemonAcceptsIsLoggedWithItsProjectAndReason: R1's message that cannot
// be recorded yet. OSSV has no address, and no daemon accepts its snapshot request (state table
// S2): its message's starting read is a failed read, and its line names OSSV and the reason, that
// no daemon accepted the request and the project names no address. Readers take OSSV as not
// configured. The message holds the read, owed for retry. Once OSSV's daemon answers and the read's
// minute has passed, the message's redelivery makes the read, which records the snapshot: the
// message's own move (implementing) is in the stored rows.
func TestAMessageWhoseSnapshotNoDaemonAcceptsIsLoggedWithItsProjectAndReason(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	seedProject(t, rig.database, "OSSV")
	daemons := rig.snapshotDaemons()
	rig.start()
	rig.publish("OSSV", change(11, "OSSV-1", moved("phase", "implementing")))
	read := rig.awaitWholeReadsOf("OSSV", 1)[0]
	requireWholeRead(t, read, ReadReasonStart, false)
	requireFailedWith(t, "OSSV's starting read", read, ErrSnapshotNotAccepted)
	line := rig.wholeReadLinesOf("OSSV", 1)[0]
	if line["level"] != "INFO" || line["project"] != "OSSV" || line["reason"] != ReadReasonStart || line["ok"] != false ||
		!strings.Contains(fmt.Sprint(line["error"]), ErrSnapshotNotAccepted.Error()) {
		t.Errorf("the failed read's line = %v, want INFO naming OSSV, the reason %s and the error %q", line, ReadReasonStart, ErrSnapshotNotAccepted)
	}
	if isConfigured(t, rig.database, "OSSV") {
		t.Errorf("OSSV reads as configured after a read no daemon accepted, want not configured")
	}
	held := rig.awaitLogRecords(heldLine, 1)
	if held[0]["project"] != "OSSV" {
		t.Errorf("the hand-back logged = %v, want OSSV's message holding the read", held)
	}
	if c := cursorOf(t, rig.database, "OSSV"); c.stateURL != BusIdentity || c.stateID != nil || !slices.Contains(c.readReasons, ReadReasonRetry) {
		t.Errorf("OSSV's cursor after the failed read is %s, want it to follow the bus with no store and the read owed for retry", c)
	}

	daemons.answer("OSSV", wholeAnswer(t, daemonState("OSSV", 11, inPhaseOf("OSSV", "implementing")), 11, 1))
	rig.clock.advance(ReadRetryAfter + time.Second)
	rig.settled()
	reads := wholeReadsOf(t, rig.database, "OSSV")
	if len(reads) != 2 {
		t.Fatalf("OSSV's whole reads are %v, want the failed starting read and the retry", reads)
	}
	requireWholeRead(t, reads[1], ReadReasonRetry, true)
	if got := history(t, rig.database, "OSSV", "OSSV-1", FieldPhase); !slices.Equal(got, []string{`"implementing"`}) {
		t.Errorf("OSSV-1's phase history is %v, want the message's implementing, which the read after it recorded", got)
	}
	if !isConfigured(t, rig.database, "OSSV") {
		t.Errorf("OSSV reads as not configured after its daemon answered, want configured")
	}
}

// inPhaseOf is planning(project) with <project>-1 in phase.
func inPhaseOf(project, phase string) string {
	return strings.Replace(planning(project), `"planning"`, fmt.Sprintf("%q", phase), 1)
}

// TestABootOfAProjectWithATypedAddressReadsItOnce: INFRA's address is typed, and its daemon at
// first answers no snapshot request (state table S5): its starting read reads the address over HTTP
// once the accept bound has passed, and the address stays typed. The daemon then takes the release
// that answers, and boots: the boot calls for one whole read (ReadReasonAddress), which takes the
// snapshot and retires the address in its transaction, logging the retirement with the project;
// the cursor keeps following the address and the boot is applied after the read. The address is
// read no more, and a later boot of the daemon, the address retired, calls for no read.
func TestABootOfAProjectWithATypedAddressReadsItOnce(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedTypedProject(t, rig.database, "INFRA", daemon.URL)
	daemons := rig.snapshotDaemons()
	rig.start()
	rig.awaitStartingRead("INFRA")
	if line := rig.wholeReadLinesOf("INFRA", 1)[0]; line["transport"] != transportAddress || line["unaccepted"] == nil {
		t.Errorf("INFRA's starting read line = %v, want the address read once no daemon accepted the request", line)
	}
	if retiredAt(t, rig.database, "INFRA") != nil {
		t.Fatalf("INFRA's address retired at a read its daemon did not answer")
	}

	daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", 11, planning("INFRA")), 11, 1))
	rig.publish("INFRA", booted(11, stateSchema, 2))
	rig.settled()
	reads := wholeReadsOf(t, rig.database, "INFRA")
	if len(reads) != 2 {
		t.Fatalf("INFRA's whole reads are %v, want the starting read and the boot's", reads)
	}
	requireWholeRead(t, reads[1], ReadReasonAddress, true)
	if line := rig.wholeReadLinesOf("INFRA", 2)[1]; line["transport"] != transportSnapshot {
		t.Errorf("the boot's read line = %v, want transport %s", line, transportSnapshot)
	}
	if retiredAt(t, rig.database, "INFRA") == nil {
		t.Errorf("INFRA's address is typed after its daemon answered the snapshot request, want it retired")
	}
	if retired := rig.awaitLogRecords(retiredLine, 1); retired[0]["project"] != "INFRA" || retired[0]["level"] != "INFO" {
		t.Errorf("the retirement lines = %v, want one at INFO naming INFRA", retired)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.stateURL != daemon.URL || c.lastSeq == nil || *c.lastSeq != 11 || c.readOwed {
		t.Errorf("INFRA's cursor is %s, want it to follow the address at the boot's 11 with nothing owed", c)
	}

	rig.publish("INFRA", booted(12, stateSchema, 2))
	rig.publish("INFRA", change(13, "INFRA-1", moved("phase", "implementing")))
	rig.settled()
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 2 {
		t.Errorf("INFRA's whole reads after a boot of its retired address are %v, want no more", reads)
	}
	if served := daemon.served(); served != 1 {
		t.Errorf("INFRA's address served %d reads, want the starting read's alone", served)
	}
	requireLastSeq(t, rig.database, "INFRA", 13)
}

// TestATakeOverReadsEachProjectWithATypedAddressOnce: each take-over reads each project whose
// address is typed, once (ReadReasonAddress), and no other project that owes nothing. INFRA and
// LINUX have typed addresses, BET a retired one, and OSSV none, recorded from its snapshot. At the
// first take-over INFRA's, LINUX's and BET's daemons answer no request, so each starting read reads
// the address. A minute on, INFRA's daemon answers requests and LINUX's still does not, and a
// second intake takes over: it reads INFRA, whose snapshot retires its address, and LINUX, whose
// address it reads once the accept bound has passed, which keeps it typed and leaves the cursor
// where it stands; it reads neither BET nor OSSV. A minute on, a third take-over reads LINUX alone.
func TestATakeOverReadsEachProjectWithATypedAddressOnce(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemons := rig.snapshotDaemons()
	addresses := map[string]*fakeDaemon{}
	for _, project := range []string{"INFRA", "LINUX", "BET"} {
		addresses[project] = newFakeDaemon(t, daemonState(project, 10, planning(project)))
	}
	seedTypedProject(t, rig.database, "INFRA", addresses["INFRA"].URL)
	seedTypedProject(t, rig.database, "LINUX", addresses["LINUX"].URL)
	seedLegionProject(t, rig.database, "BET", addresses["BET"].URL)
	seedProject(t, rig.database, "OSSV")
	daemons.answer("OSSV", wholeAnswer(t, daemonState("OSSV", 10, planning("OSSV")), 10, 1))
	rig.start()
	rig.publish("OSSV", change(11, "OSSV-1", moved("phase", "implementing")))
	rig.awaitWholeReads(4)
	rig.settled()
	reasons := func(project string) []string {
		var got []string
		for _, read := range wholeReadsOf(t, rig.database, project) {
			if !read.ok {
				t.Errorf("a whole read of %s failed: %s", project, read)
			}
			got = append(got, *read.reason)
		}
		return got
	}
	takeOver := func(reads int) {
		t.Helper()
		rig.clock.advance(ReadRetryAfter + time.Second)
		rig.stop()
		rig.start()
		rig.awaitWholeReads(reads)
		for _, project := range []string{"INFRA", "LINUX", "BET", "OSSV"} {
			rig.drained(project)
		}
	}
	want := map[string][]string{
		"INFRA": {ReadReasonStart}, "LINUX": {ReadReasonStart}, "BET": {ReadReasonStart}, "OSSV": {ReadReasonStart},
	}
	check := func(when string) {
		t.Helper()
		for project, reads := range want {
			if got := reasons(project); !slices.Equal(got, reads) {
				t.Errorf("%s: %s's whole reads are for %v, want %v", when, project, got, reads)
			}
		}
	}
	check("after the first take-over")

	daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", 10, planning("INFRA")), 10, 1))
	daemons.answer("BET", wholeAnswer(t, daemonState("BET", 10, planning("BET")), 10, 1))
	takeOver(6)
	want["INFRA"] = append(want["INFRA"], ReadReasonAddress)
	want["LINUX"] = append(want["LINUX"], ReadReasonAddress)
	check("after the second take-over")
	if retiredAt(t, rig.database, "INFRA") == nil || retiredAt(t, rig.database, "LINUX") != nil {
		t.Errorf("INFRA's address retired at %v and LINUX's at %v, want INFRA's alone retired: LINUX's daemon answers no request",
			retiredAt(t, rig.database, "INFRA"), retiredAt(t, rig.database, "LINUX"))
	}
	lines := rig.wholeReadLinesOf("LINUX", 2)
	if lines[1]["transport"] != transportAddress {
		t.Errorf("LINUX's take-over read line = %v, want the address read", lines[1])
	}
	for _, project := range []string{"INFRA", "LINUX"} {
		requireLastSeq(t, rig.database, project, 10)
	}

	takeOver(7)
	want["LINUX"] = append(want["LINUX"], ReadReasonAddress)
	check("after the third take-over")
}

// TestABusAnswerRetiresTheAddressAndKeepsTheCursor: R4, INFRA's and LINUX's records go on with no
// gap. INFRA's address is typed and its daemon answers no snapshot request: the starting read reads
// the address at 10 (planning), and the move at 11 (implementing) is applied. The daemon then takes
// the release that answers, boots at 12, and moves at 13 (testing) and 14 (reviewing); its snapshot
// is at 14. The boot's read retires the address and leaves the cursor at 11, following the address,
// so the boot and the moves at 13 and 14 are taken after it in their order. A move at 15 (merging)
// follows. Each move, before, during and after the retirement, is in legion_observations once, in
// order, and no other row is written.
func TestABusAnswerRetiresTheAddressAndKeepsTheCursor(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedTypedProject(t, rig.database, "INFRA", daemon.URL)
	daemons := rig.snapshotDaemons()
	rig.start()
	rig.awaitStartingRead("INFRA")
	read := storedRows(t, rig.database, "INFRA")
	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	rig.settled()

	daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", 14, inPhase("reviewing")), 14, 2))
	rig.publish("INFRA", booted(12, stateSchema, 2))
	rig.publish("INFRA", change(13, "INFRA-1", moved("phase", "testing")))
	rig.publish("INFRA", change(14, "INFRA-1", moved("phase", "reviewing")))
	rig.settled()
	rig.publish("INFRA", change(15, "INFRA-1", moved("phase", "merging")))
	rig.settled()

	reads := wholeReadsOf(t, rig.database, "INFRA")
	if len(reads) != 2 {
		t.Fatalf("INFRA's whole reads are %v, want the starting read and the boot's", reads)
	}
	requireWholeRead(t, reads[1], ReadReasonAddress, true)
	if retiredAt(t, rig.database, "INFRA") == nil {
		t.Errorf("INFRA's address is typed after its daemon answered, want it retired")
	}
	if retired := rig.awaitLogRecords(retiredLine, 1); retired[0]["project"] != "INFRA" {
		t.Errorf("the retirement lines = %v, want one naming INFRA", retired)
	}
	want := append(slices.Clone(read), `INFRA-1/phase="implementing"`, `INFRA-1/phase="testing"`, `INFRA-1/phase="reviewing"`, `INFRA-1/phase="merging"`)
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.stateURL != daemon.URL || c.lastSeq == nil || *c.lastSeq != 15 {
		t.Errorf("INFRA's cursor is %s, want it to follow the address, retired, at 15", c)
	}
}

// TestAnAddressReadAtATakeOverRecordsEachMoveTheStreamHoldsPastTheCursor: an address read is made
// where no sequence gap stands, so it skips no event the stream still holds past the cursor: each
// is recorded as its own change. INFRA's address is typed, and the first intake reads it at 10
// (planning). The intake stops. Meanwhile INFRA's daemon takes the release that answers the
// snapshot request, boots at 11, and moves at 12 (implementing) and 13 (testing), two distinct
// moves; its snapshot is at 13. A second intake takes over a minute on: its take-over calls for the
// address read, and it replays 11 to 13. Whichever comes first on INFRA's runner, the read retires
// the address and leaves the cursor at 10, and the three messages are applied after it: the stored
// history is the starting read's rows, then implementing, then testing, and nothing else. A
// snapshot recorded at 13 would have written testing alone, its current value, and the cursor moved
// to 13 would have dropped 12.
func TestAnAddressReadAtATakeOverRecordsEachMoveTheStreamHoldsPastTheCursor(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedTypedProject(t, rig.database, "INFRA", daemon.URL)
	daemons := rig.snapshotDaemons()
	rig.start()
	rig.awaitStartingRead("INFRA")
	read := storedRows(t, rig.database, "INFRA")
	rig.stop()

	daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", 13, inPhase("testing")), 13, 2))
	rig.publish("INFRA", booted(11, stateSchema, 2))
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "implementing")))
	rig.publish("INFRA", change(13, "INFRA-1", moved("phase", "testing")))
	rig.acceptBound = 20 * time.Second
	rig.start()
	rig.settled()
	rig.drained("INFRA")

	reads := wholeReadsOf(t, rig.database, "INFRA")
	if len(reads) != 2 {
		t.Fatalf("INFRA's whole reads are %v, want the starting read and the take-over's address read", reads)
	}
	requireWholeRead(t, reads[1], ReadReasonAddress, true)
	if retiredAt(t, rig.database, "INFRA") == nil {
		t.Errorf("INFRA's address is typed after its daemon answered, want it retired")
	}
	want := append(slices.Clone(read), `INFRA-1/phase="implementing"`, `INFRA-1/phase="testing"`)
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	requireLastSeq(t, rig.database, "INFRA", 13)
}

// pendingSeqOf is the sequence of project's pending snapshot (legion_pending_observations), and
// whether it has one.
func pendingSeqOf(t *testing.T, database *store.Store, project string) (int64, bool) {
	t.Helper()
	var seq int64
	err := database.Pool.QueryRow(t.Context(), `select seq from legion_pending_observations where project = $1`, project).Scan(&seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read the pending snapshot of %s: %v", project, err)
	}
	return seq, true
}

// schemaReadPending opens a rig whose INFRA daemon (its address retired, so its read takes no
// address read of its own) is read at 10 (planning), then boots at 11 under a new schema version
// whose migration rewrote INFRA-1's tree outside any event, and serves its whole state at 13
// (testing, the rewritten tree), past two moves the stream does not hold yet. The boot alone
// reaches the intake, inside no read's minute: its schema read is made at once, leaves the cursor
// at 11, the boot's own sequence once the boot is taken, keeps the snapshot pending at 13, and
// records nothing of it. It answers the rig and the rows the starting read stored.
func schemaReadPending(t *testing.T) (*intakeRig, []string) {
	t.Helper()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", daemon.URL)
	rig.start()
	rig.awaitStartingRead("INFRA")
	read := storedRows(t, rig.database, "INFRA")
	rig.clock.advance(ReadRetryAfter + time.Second)

	migrated := strings.Replace(daemonState("INFRA", 13, strings.Replace(inPhase("testing"), `"tree":"INFRA-1"`, `"tree":"INFRA-root"`, 1)),
		fmt.Sprintf(`"schemaVersion":%d`, stateSchema), fmt.Sprintf(`"schemaVersion":%d`, stateSchema+1), 1)
	daemon.serves(migrated)
	rig.publish("INFRA", booted(11, stateSchema+1, 2))
	rig.settled()

	reads := wholeReadsOf(t, rig.database, "INFRA")
	if len(reads) != 2 {
		t.Fatalf("INFRA's whole reads are %v, want the starting read and the boot's schema read", reads)
	}
	requireWholeRead(t, reads[1], ReadReasonSchema, true)
	if seq, found := pendingSeqOf(t, rig.database, "INFRA"); !found || seq != 13 {
		t.Fatalf("INFRA's pending snapshot is at %d (found %v), want the schema read's, at 13", seq, found)
	}
	requireLastSeq(t, rig.database, "INFRA", 11)
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, read) {
		t.Fatalf("INFRA's stored rows after the schema read are\n%v\nwant the starting read's alone\n%v", got, read)
	}
	return rig, read
}

// TestASchemaReadAtABootRecordsEachMoveTheStreamHoldsPastTheCursorAndTheRewrites: a schema read is
// made where no sequence gap stands, so it skips no event the stream still holds past the cursor,
// and what a migration of the daemon's store rewrote outside any event is recorded after those
// events. The boot's schema read keeps its snapshot pending at 13 (schemaReadPending). The moves at
// 12 (implementing) and 13 (testing) then come: each is recorded as its own change, and the batch
// that reaches 13 records the snapshot after them, which writes the rewritten tree alone, once.
// A snapshot recorded at the read would have written testing alone and dropped implementing.
func TestASchemaReadAtABootRecordsEachMoveTheStreamHoldsPastTheCursorAndTheRewrites(t *testing.T) {
	t.Parallel()
	rig, read := schemaReadPending(t)

	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "implementing")))
	rig.publish("INFRA", change(13, "INFRA-1", moved("phase", "testing")))
	rig.settled()

	want := append(slices.Clone(read), `INFRA-1/phase="implementing"`, `INFRA-1/phase="testing"`, `INFRA-1/tree="INFRA-root"`)
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	if seq, found := pendingSeqOf(t, rig.database, "INFRA"); found {
		t.Errorf("INFRA's snapshot is still pending at %d after the batch that reached it, want it recorded and gone", seq)
	}
	requireLastSeq(t, rig.database, "INFRA", 13)
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 2 {
		t.Errorf("INFRA's whole reads are %v, want the starting read and the schema read alone", reads)
	}
}

// TestAPendingSnapshotTheCursorPassedIsDroppedUnrecorded: a pending snapshot is recorded only by the
// batch that moves the cursor from below its sequence. One the cursor stands at already when a
// batch comes, as a process of the release before this one leaves it after a rollback, since that
// release knows no pending snapshot, may hold stale values, and is dropped unrecorded. The boot's
// schema read keeps its snapshot pending at 13 (schemaReadPending); the cursor is then moved to 13
// outside this build's intake, and a move at 14 (reviewing) comes. Its batch records the move
// alone, and the snapshot is gone with its tree never recorded.
func TestAPendingSnapshotTheCursorPassedIsDroppedUnrecorded(t *testing.T) {
	t.Parallel()
	rig, read := schemaReadPending(t)
	if _, err := rig.database.Pool.Exec(t.Context(), `update legion_event_cursors set last_seq = 13 where project = 'INFRA'`); err != nil {
		t.Fatalf("move INFRA's cursor to 13 as an earlier release would: %v", err)
	}

	rig.publish("INFRA", change(14, "INFRA-1", moved("phase", "reviewing")))
	rig.settled()

	want := append(slices.Clone(read), `INFRA-1/phase="reviewing"`)
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	if seq, found := pendingSeqOf(t, rig.database, "INFRA"); found {
		t.Errorf("INFRA's snapshot is still pending at %d after a batch past it, want it dropped", seq)
	}
	requireLastSeq(t, rig.database, "INFRA", 14)
}

// TestAnAddressReadInsideTheMinuteOfTheLastReadIsDeferredAndMade: the read of a typed address is
// deferred, never dropped, where it comes inside ReadRetryAfter of the project's last read. INFRA's
// address is typed, and the first intake reads it (its daemon answers no request). The intake stops,
// INFRA's daemon takes the release that answers, and a second intake takes over at once, inside the
// minute of that read: its call for the address read finds it not due and defers one call for when
// it is (readAnswer.later). INFRA publishes nothing. Once the intake's clock passes the minute, the
// deferred call makes the read, which retires the address.
func TestAnAddressReadInsideTheMinuteOfTheLastReadIsDeferredAndMade(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedTypedProject(t, rig.database, "INFRA", daemon.URL)
	daemons := rig.snapshotDaemons()
	rig.start()
	rig.awaitWholeReads(1)
	requireWholeRead(t, wholeReadsOf(t, rig.database, "INFRA")[0], ReadReasonStart, true)
	rig.stop()

	daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", 10, planning("INFRA")), 10, 1))
	rig.acceptBound = 20 * time.Second
	deferred := rig.clock.deferredCalls()
	rig.start()
	rig.awaitDeferredCalls(deferred+1, "the take-over, inside the minute of INFRA's read,")
	rig.drained("INFRA")
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 {
		t.Fatalf("INFRA's whole reads inside the minute are %v, want the starting read alone", reads)
	}

	rig.clock.advance(ReadRetryAfter + time.Second)
	reads := rig.awaitWholeReadsOf("INFRA", 2)
	requireWholeRead(t, reads[1], ReadReasonAddress, true)
	if retiredAt(t, rig.database, "INFRA") == nil {
		t.Errorf("INFRA's address is typed after the deferred read took its daemon's snapshot, want it retired")
	}
}

// heldAnswer is a daemon's answer that accepts a snapshot request (part 0) and holds its body back,
// for the test to publish (rig.mustPublishSnapshot) or never.
func heldAnswer(request snapshotRequestSeen) []map[string]any {
	return []map[string]any{partZero(request, rigRun)}
}

// busyAnswer is a daemon's answer to a snapshot request that is the error busy
// (contracts.LegionStateSnapshotBusy): another snapshot of the daemon is in flight.
func busyAnswer(request snapshotRequestSeen) []map[string]any {
	return []map[string]any{errorAnswer(request, rigRun, contracts.LegionStateSnapshotBusy)}
}

// takeOverAfterTheRelease opens a rig whose INFRA address is typed, which a first intake reads at
// 10 (planning) while INFRA's daemon answers no snapshot request. That intake stops, and the daemon
// takes the release that answers the request: it answers each request from then on with answers
// in turn, and every request past them with the last. A second intake then takes over, a minute
// after the starting read, and its take-over calls for the address read. It answers the rig, the
// responder, the fake daemon behind INFRA's address and the rows the starting read stored.
func takeOverAfterTheRelease(t *testing.T, answers ...snapshotAnswer) (*intakeRig, *snapshotDaemons, *fakeDaemon, []string) {
	t.Helper()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedTypedProject(t, rig.database, "INFRA", daemon.URL)
	daemons := rig.snapshotDaemons()
	rig.start()
	rig.awaitStartingRead("INFRA")
	read := storedRows(t, rig.database, "INFRA")
	rig.stop()

	var mu sync.Mutex
	daemons.answer("INFRA", func(request snapshotRequestSeen) []map[string]any {
		mu.Lock()
		answer := answers[0]
		if len(answers) > 1 {
			answers = answers[1:]
		}
		mu.Unlock()
		return answer(request)
	})
	rig.acceptBound = 20 * time.Second
	rig.start()
	return rig, daemons, daemon, read
}

// publishMove publishes INFRA-1's move to the phase "move <seq>" as INFRA's message at seq, and
// answers the row the move stores (storedRows).
func (r *intakeRig) publishMove(seq int) string {
	r.t.Helper()
	phase := fmt.Sprintf("move %d", seq)
	r.publish("INFRA", change(seq, "INFRA-1", moved("phase", phase)))
	return fmt.Sprintf("INFRA-1/phase=%q", phase)
}

// publishMoves publishes INFRA-1's moves from from through through (publishMove), back to back,
// and answers the rows they store, in order.
func (r *intakeRig) publishMoves(from, through int) []string {
	r.t.Helper()
	var rows []string
	for seq := from; seq <= through; seq++ {
		rows = append(rows, r.publishMove(seq))
	}
	return rows
}

// requireOneCut fails unless the rig logged one cut of INFRA's read (cutReadLine), for reasons, with
// waiting messages and request, "none" for a read cut as it registered.
func (r *intakeRig) requireOneCut(reasons string, waiting int, request string) {
	r.t.Helper()
	if cut := r.logRecords(cutReadLine); len(cut) != 1 || cut[0]["project"] != "INFRA" || cut[0]["reasons"] != reasons ||
		cut[0]["waiting"] != float64(waiting) || cut[0]["request"] != request {
		r.t.Errorf("the cut lines are %v, want one naming INFRA, %s, %d messages waiting and the request %s", cut, reasons, waiting, request)
	}
}

// TestABurstPastTheCapDuringACutAddressReadLosesNoMove: a burst of moves past the cap while an
// address read is in flight loses no move. An address read is made where no sequence gap stands,
// so each move the stream holds past the cursor is recorded as its own change, the read is cut
// short once stateKeepWaiting of its project's messages are keyed to its runner, the answer the
// daemon serves to it is recorded once it comes, and the moves that pass the cap all the same are
// taken from the stream by the fill they queue. INFRA's address is typed and read at 10, and its
// daemon takes the release that answers the snapshot request (takeOverAfterTheRelease): the
// take-over's address read is in flight, the daemon accepting the request and holding its answer
// back. Work the test queues holds INFRA's runner behind the read (holdRunner), so the runner falls
// behind the moves as a busy one does. INFRA publishes 22 moves back to back, 11 to 32, each to a
// phase of its own. The read is cut short at the eighth, its request named in cutReadLine, and owes
// the address read again; 16 moves wait on the runner and the rest pass the cap, the first of them
// holding the read and the others acknowledged beside the runner (crowdedLine). The runner is let
// go: the moves run in their order and the fill takes those past the cap from the stream, which
// fillLine says. The daemon's answer then comes, whole at 32, and is recorded as the late read: a
// good address read, logged as late, that retires the address and keeps nothing pending, since the
// cursor stands at its sequence already. Once the minute passes, the move that held the read comes
// back, finds nothing owed and is acknowledged. Every move is in the stored history in order, only
// the take-over's request was published after the starting read's, the address retired with no
// read beyond the late one, and the cursor stands at 32 owing nothing, with no holder. Without the
// fill, the moves past the cap would have been acknowledged unapplied and left a gap read owed,
// whose snapshot records their last value alone.
func TestABurstPastTheCapDuringACutAddressReadLosesNoMove(t *testing.T) {
	t.Parallel()
	rig, daemons, _, read := takeOverAfterTheRelease(t, heldAnswer)
	held := rig.awaitRequests(daemons.taken, 2)[1]
	letRunner := rig.holdRunner("INFRA")

	want := append(slices.Clone(read), rig.publishMoves(11, 32)...)
	rig.awaitPastTheCap()
	letRunner()
	rig.waitFor(20*time.Second, func() bool {
		return lastSeqOf(t, rig, "INFRA") == 32
	}, func() string {
		return fmt.Sprintf("INFRA's cursor is %s, want every move of the burst taken, through 32", cursorOf(t, rig.database, "INFRA"))
	})
	body := daemonState("INFRA", 32, inPhase("move 32"))
	rig.mustPublishSnapshot("INFRA", bodyMessages(held, rigRun, gzipPieces(t, strings.NewReader(body), 1), len(body), 32)...)
	reads := rig.awaitWholeReadsOf("INFRA", 2)
	requireWholeRead(t, reads[1], ReadReasonAddress, true)
	rig.clock.advance(ReadRetryAfter + time.Second)
	rig.settled()
	rig.drained("INFRA")

	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 2 {
		t.Errorf("INFRA's whole reads are %v, want the starting read and the late address read alone", reads)
	}
	if requests := daemons.requestsOf("INFRA"); len(requests) != 2 {
		t.Errorf("INFRA's daemon was asked %d times, want the starting read's request and the take-over's alone", len(requests))
	}
	rig.requireFilledLast()
	rig.requireOneCut(ReadReasonAddress, stateKeepWaiting, held.id)
	if late := rig.wholeReadLinesOf("INFRA", 2)[1]; late["late"] != true || late["pending"] != false || late["request"] != held.id {
		t.Errorf("the late read's line = %v, want it late, keeping nothing pending, naming the request %s", late, held.id)
	}
	if retiredAt(t, rig.database, "INFRA") == nil {
		t.Errorf("INFRA's address is typed after its daemon's late answer, want it retired")
	}
	if seq, found := pendingSeqOf(t, rig.database, "INFRA"); found {
		t.Errorf("INFRA's snapshot is pending at %d, want none: the cursor stood at the late answer's sequence", seq)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq == nil || *c.lastSeq != 32 || c.readOwed || c.readHolder != nil {
		t.Errorf("INFRA's cursor is %s, want it at 32 with nothing owed and no holder", c)
	}
}

// TestAnAddressReadThatStartsBehindAFullRunnerIsCutAsItRegisters: a read made where no sequence
// gap stands that starts with stateKeepWaiting of its project's messages keyed to its runner
// already, the message that makes it among them, is cut as it registers, before its fetch
// publishes any request (cutCrowded, reads). INFRA's address is typed and read at 10. Its runner is
// held while INFRA's daemon boots at 11, which calls for the address read, and moves from 12 to
// 19, so nine messages wait there; then the runner is let go. The boot's read is cut at once: no
// snapshot request is published, the cut line names nine messages and no request, no message
// reaches the crowded key, every move is stored, and the cursor owes the address read, held by the
// boot. Once the minute passes the boot makes it: INFRA's daemon answers whole at 20, past the
// cursor, so the read keeps the cursor and retires the address, and the move at 20 records the
// snapshot after itself. A read cut only for each message keyed after it began would hold the
// runner its whole length with the runner full, and a message past the cap would be skipped.
func TestAnAddressReadThatStartsBehindAFullRunnerIsCutAsItRegisters(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedTypedProject(t, rig.database, "INFRA", daemon.URL)
	daemons := rig.snapshotDaemons()
	rig.start()
	rig.awaitStartingRead("INFRA")
	read := storedRows(t, rig.database, "INFRA")
	daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", 20, inPhase("move 20")), 20, 1))

	release := rig.holdRunner("INFRA")
	rig.publish("INFRA", booted(11, stateSchema, 2))
	boot := rig.lastStreamSeq()
	want := slices.Clone(read)
	for seq := 12; seq <= 19; seq++ {
		want = append(want, rig.publishMove(seq))
	}
	rig.waitFor(20*time.Second, func() bool { return rig.waitingOn("INFRA") == 9 }, func() string {
		return fmt.Sprintf("%d of INFRA's messages wait on its held runner, want the boot and the eight moves", rig.waitingOn("INFRA"))
	})
	release()
	// Every message has run: each one the durable has not acknowledged is parked, the boot holding
	// the owed read where its read was cut.
	rig.waitFor(20*time.Second, func() bool {
		_, judged := rig.judgedOrWaiting("INFRA")
		return judged && rig.waitingOn("INFRA") == 0 && !rig.intake.readsNow("INFRA")
	}, func() string {
		read, _ := rig.judgedOrWaiting("INFRA")
		return fmt.Sprintf("INFRA's messages have not all run once its runner was let go: %s", read)
	})

	if requests := daemons.requestsOf("INFRA"); len(requests) != 1 {
		t.Errorf("INFRA's daemon was asked %d times, want the starting read's request alone: a read cut as it registers publishes none", len(requests))
	}
	rig.requireOneCut(ReadReasonAddress, 9, "none")
	if crowded := rig.logRecords(crowdedLine); len(crowded) != 0 {
		t.Errorf("messages acknowledged unapplied beside INFRA's runner: %v, want none", crowded)
	}
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq == nil || *c.lastSeq != 19 || !slices.Equal(c.readReasons, []string{ReadReasonAddress}) ||
		c.readHolder == nil || uint64(*c.readHolder) != boot {
		t.Errorf("INFRA's cursor is %s, want it at 19 owing the address read, held by the boot (stream sequence %d)", c, boot)
	}

	rig.clock.advance(ReadRetryAfter + time.Second)
	reads := rig.awaitWholeReadsOf("INFRA", 2)
	requireWholeRead(t, reads[1], ReadReasonAddress, true)
	want = append(want, rig.publishMove(20))
	rig.settled()
	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows after the address read are\n%v\nwant\n%v", got, want)
	}
	if retiredAt(t, rig.database, "INFRA") == nil {
		t.Errorf("INFRA's address is typed after its daemon answered, want it retired")
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq == nil || *c.lastSeq != 20 || c.readOwed || c.readHolder != nil {
		t.Errorf("INFRA's cursor is %s, want it at 20 with nothing owed and no holder", c)
	}
}

// TestACutAddressReadNoDaemonAnswersIsOwedNoMore: a read made for the address alone that the
// intake cut short, and whose snapshot request no daemon answers within the accept bound of its
// start, leaves the address read owed no more: no daemon of a release that answers the request
// runs, and the read would only be cut again while INFRA's messages keep coming. INFRA's address
// is typed and read at 10, and its daemon still answers no request: the take-over calls for the
// address read, and INFRA's eight moves cut it short.
//   - Cut within the accept bound: the read waits for an answer when the moves cut it, and reads
//     no address. The cursor owes the address read again until the intake's clock passes the
//     accept bound.
//   - Cut while the address is read: the accept bound has passed with no answer, and the read
//     reads the address in the request's place, which INFRA's daemon holds, when the moves cut it.
//
// Then the cursor owes nothing and names no holder, the address served no read but the starting
// read's and the one the cut ended, and the line that says so is logged once, naming INFRA.
func TestACutAddressReadNoDaemonAnswersIsOwedNoMore(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// reading is whether the moves cut the read while it reads the address, and served how many
		// reads the address serves in all.
		reading bool
		served  int
	}{
		{name: "cut within the accept bound", served: 1},
		{name: "cut while the address is read", reading: true, served: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIntakeRig(t)
			daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
			seedTypedProject(t, rig.database, "INFRA", daemon.URL)
			daemons := rig.snapshotDaemons()
			rig.start()
			rig.awaitStartingRead("INFRA")
			rig.stop()
			if tc.reading {
				daemon.holds(t)
			} else {
				// The daemon answers nothing, and the cut comes while the read waits for its answer:
				// the test moves the rig's clock past the accept bound itself, once the read is cut.
				daemons.answer("INFRA", silentAnswer)
				rig.acceptBound = 20 * time.Second
			}
			rig.start()
			request := rig.awaitRequests(daemons.taken, 2)[1]
			if tc.reading {
				daemon.awaitServed(t, "the take-over's read to read INFRA's address once no daemon accepted its request", 2)
			}
			rig.publishMoves(11, 10+stateKeepWaiting)
			rig.settledHolding(1)
			rig.requireOneCut(ReadReasonAddress, stateKeepWaiting, request.id)
			if !tc.reading {
				if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonAddress}) {
					t.Fatalf("control: INFRA's cursor after the cut is %s, want it owing the address read again", c)
				}
				rig.clock.advance(rig.acceptBound)
			}

			var c cursorRow
			rig.waitFor(20*time.Second, func() bool {
				c = cursorOf(t, rig.database, "INFRA")
				return !c.readOwed && c.readHolder == nil
			}, func() string {
				return fmt.Sprintf("INFRA's cursor is %s, want nothing owed and no holder once no daemon answered within the accept bound", c)
			})
			if served := daemon.served(); served != tc.served {
				t.Errorf("INFRA's address served %d reads, want %d: the starting read's, and the cut read's where the cut ended its address read", served, tc.served)
			}
			if lines := rig.awaitLogRecords(unansweredLine, 1); len(lines) != 1 || lines[0]["project"] != "INFRA" {
				t.Errorf("the lines of an unanswered cut read are %v, want one naming INFRA", lines)
			}
			if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 {
				t.Errorf("INFRA's whole reads are %v, want the starting read alone", reads)
			}
		})
	}
}

// TestACutSchemaReadAnsweredLateKeepsItsSnapshotWhereTheCursorHasNotPassedIt: the late answer of a
// schema read the intake cut short is kept pending where its snapshot is still past the cursor, so
// what the migration rewrote lands after the moves at or below it, and keeps nothing where the
// cursor has passed it. INFRA's address is retired and its daemon answers the snapshot request: its
// starting read takes the snapshot at 10. The daemon then boots at 11 under a new schema version,
// whose migration rewrote INFRA-1's tree outside any event, and the boot's schema read is in flight,
// its answer held back, while INFRA moves from 12 to 18: the read is cut short once
// stateKeepWaiting messages are keyed to INFRA's runner, the boot among them, and the moves are
// applied, so the cursor stands at 18, owing the schema read, held by the boot.
//   - At 20, past the cursor: the late answer is kept pending at 20 and owes the schema read no
//     more; the moves at 19 and 20 then come, and the batch that reaches 20 records the rewritten
//     tree after them.
//   - At 15, which the cursor has passed: the late answer keeps nothing, owes the schema read no
//     more, and its line says it kept nothing pending; the tree is never recorded.
func TestACutSchemaReadAnsweredLateKeepsItsSnapshotWhereTheCursorHasNotPassedIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		seq     int
		pending bool
	}{
		{name: "past the cursor", seq: 20, pending: true},
		{name: "passed by the cursor", seq: 15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIntakeRig(t)
			rig.acceptBound = 20 * time.Second
			daemon := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
			seedLegionProject(t, rig.database, "INFRA", daemon.URL)
			daemons := rig.snapshotDaemons()
			daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", 10, planning("INFRA")), 10, 1))
			rig.start()
			rig.awaitStartingRead("INFRA")
			want := storedRows(t, rig.database, "INFRA")

			daemons.answer("INFRA", heldAnswer)
			rig.publish("INFRA", booted(11, stateSchema+1, 2))
			held := rig.awaitRequests(daemons.taken, 2)[1]
			want = append(want, rig.publishMoves(12, 18)...)
			rig.settledHolding(1)
			rig.requireOneCut(ReadReasonSchema, stateKeepWaiting, held.id)
			if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq == nil || *c.lastSeq != 18 || !slices.Equal(c.readReasons, []string{ReadReasonSchema}) {
				t.Fatalf("control: INFRA's cursor after the cut is %s, want it at 18 owing the schema read", c)
			}

			migrated := strings.Replace(daemonState("INFRA", tc.seq,
				strings.Replace(inPhase(fmt.Sprintf("move %d", tc.seq)), `"tree":"INFRA-1"`, `"tree":"INFRA-root"`, 1)),
				fmt.Sprintf(`"schemaVersion":%d`, stateSchema), fmt.Sprintf(`"schemaVersion":%d`, stateSchema+1), 1)
			rig.mustPublishSnapshot("INFRA", bodyMessages(held, rigRun, gzipPieces(t, strings.NewReader(migrated), 1), len(migrated), tc.seq)...)
			reads := rig.awaitWholeReadsOf("INFRA", 2)
			requireWholeRead(t, reads[1], ReadReasonSchema, true)
			if late := rig.wholeReadLinesOf("INFRA", 2)[1]; late["late"] != true || late["pending"] != tc.pending {
				t.Errorf("the late read's line = %v, want it late, with pending %t", late, tc.pending)
			}
			seq, found := pendingSeqOf(t, rig.database, "INFRA")
			if found != tc.pending || (found && seq != int64(tc.seq)) {
				t.Errorf("INFRA's pending snapshot is at %d (found %t), want one at %d: %t", seq, found, tc.seq, tc.pending)
			}
			if c := cursorOf(t, rig.database, "INFRA"); c.readOwed || c.readHolder != nil {
				t.Errorf("INFRA's cursor after the late answer is %s, want the schema read owed no more and no holder", c)
			}

			if tc.pending {
				want = append(want, rig.publishMove(19), rig.publishMove(20), `INFRA-1/tree="INFRA-root"`)
			}
			rig.clock.advance(ReadRetryAfter + time.Second)
			rig.settled()
			if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
				t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
			}
			if seq, found := pendingSeqOf(t, rig.database, "INFRA"); found {
				t.Errorf("INFRA's snapshot is still pending at %d, want it recorded and gone", seq)
			}
		})
	}
}

// TestACutReadDuringAWriteOfAnotherURLOwesNothingOnTheResetCursor: a write of the setting that
// names another daemon while a read made for the address is in flight resets the cursor, and the
// cut of that read then owes nothing on it, since the read the reset calls for is the starting
// read; the read's late answer, of the daemon the setting no longer names, records nothing. INFRA's
// address is typed and read at 10, and its daemon takes the release that answers the snapshot
// request (takeOverAfterTheRelease): the take-over's address read is in flight, its answer held
// back, when a PUT names another address. INFRA's eight moves then cut the read short, each a
// message of the store the setting named before. The cursor owes no address read, the late answer
// is not recorded, which the line of a read whose source moved says, and the new address stays
// typed.
func TestACutReadDuringAWriteOfAnotherURLOwesNothingOnTheResetCursor(t *testing.T) {
	t.Parallel()
	rig, daemons, _, _ := takeOverAfterTheRelease(t, heldAnswer)
	held := rig.awaitRequests(daemons.taken, 2)[1]
	other := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", other.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("point INFRA at another daemon: %v", err)
	}
	rig.publishMoves(11, 10+stateKeepWaiting)
	rig.settled()
	rig.requireOneCut(ReadReasonAddress, stateKeepWaiting, held.id)

	body := daemonState("INFRA", 18, inPhase("move 18"))
	rig.mustPublishSnapshot("INFRA", bodyMessages(held, rigRun, gzipPieces(t, strings.NewReader(body), 1), len(body), 18)...)
	moved := rig.awaitLogRecords(sourceMovedLine, 1)
	rig.drained("INFRA")
	if c := cursorOf(t, rig.database, "INFRA"); slices.Contains(c.readReasons, ReadReasonAddress) {
		t.Errorf("INFRA's cursor is %s, want no address read owed on the cursor the write reset", c)
	}
	if moved[0]["project"] != "INFRA" {
		t.Errorf("the line of a read whose source moved = %v, want it naming INFRA", moved[0])
	}
	if reads := wholeReadsOf(t, rig.database, "INFRA"); len(reads) != 1 {
		t.Errorf("INFRA's whole reads are %v, want the starting read alone: the late answer is of the daemon the setting named before", reads)
	}
	if retiredAt(t, rig.database, "INFRA") != nil {
		t.Errorf("INFRA's new address retired at the late answer of the daemon the setting named before")
	}
}

// TestAnAddressReadAnsweredBusyIsOwedAgainAndItsRetryKeepsTheCursor: a failed address read is owed
// again for the address, not for retry, so the read after it is made where no sequence gap stands
// too, and records each move the stream holds past the cursor as its own change. INFRA's address is
// typed and read at 10, and its daemon takes the release that answers the snapshot request
// (takeOverAfterTheRelease): it answers the take-over's address read busy, a failed read, after
// which the cursor owes the address read and nothing else, and no message holds it. A minute on,
// INFRA's move at 11 makes the owed read, and the daemon accepts it and holds its answer back while
// INFRA moves at 12, 13 and 14, each to a phase of its own; it then answers whole at 14. The read
// keeps the cursor at 10 and retires the address, and the four moves are applied after it: the
// stored history is the starting read's rows, then each move, and nothing else. A read owed for
// retry would have recorded its snapshot at 14 and moved the cursor there, so the history would
// hold the last move alone.
func TestAnAddressReadAnsweredBusyIsOwedAgainAndItsRetryKeepsTheCursor(t *testing.T) {
	t.Parallel()
	rig, daemons, _, read := takeOverAfterTheRelease(t, busyAnswer, heldAnswer)
	reads := rig.awaitWholeReadsOf("INFRA", 2)
	requireWholeRead(t, reads[1], ReadReasonAddress, false)
	requireFailedWith(t, "the take-over's address read", reads[1], ErrSnapshotBusy)
	rig.drained("INFRA")
	if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq == nil || *c.lastSeq != 10 ||
		!slices.Equal(c.readReasons, []string{ReadReasonAddress}) || c.readHolder != nil {
		t.Errorf("INFRA's cursor after the busy answer is %s, want it at 10 owing the address read again, not a retry, with no holder", c)
	}
	if retiredAt(t, rig.database, "INFRA") != nil {
		t.Fatalf("INFRA's address retired at a read its daemon answered busy")
	}

	rig.clock.advance(ReadRetryAfter + time.Second)
	want := append(slices.Clone(read), rig.publishMove(11))
	retry := rig.awaitRequests(daemons.taken, 3)[2]
	for seq := 12; seq <= 14; seq++ {
		want = append(want, rig.publishMove(seq))
	}
	rig.waitFor(20*time.Second, func() bool { return rig.waitingOn("INFRA") == 4 }, func() string {
		return fmt.Sprintf("%d of INFRA's messages wait on its runner, want the move at 11, whose read is in flight, and the three behind it", rig.waitingOn("INFRA"))
	})
	body := daemonState("INFRA", 14, inPhase("move 14"))
	rig.mustPublishSnapshot("INFRA", bodyMessages(retry, rigRun, gzipPieces(t, strings.NewReader(body), 1), len(body), 14)...)
	rig.settled()

	if got := storedRows(t, rig.database, "INFRA"); !slices.Equal(got, want) {
		t.Errorf("INFRA's stored rows are\n%v\nwant\n%v", got, want)
	}
	reads = wholeReadsOf(t, rig.database, "INFRA")
	if len(reads) != 3 {
		t.Fatalf("INFRA's whole reads are %v, want the starting read, the busy address read and its retry", reads)
	}
	requireWholeRead(t, reads[2], ReadReasonAddress, true)
	if retiredAt(t, rig.database, "INFRA") == nil {
		t.Errorf("INFRA's address is typed after its daemon answered the retry, want it retired")
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.lastSeq == nil || *c.lastSeq != 14 || c.readOwed || c.readHolder != nil {
		t.Errorf("INFRA's cursor is %s, want it at 14 with nothing owed and no holder", c)
	}
	if seq, found := pendingSeqOf(t, rig.database, "INFRA"); found {
		t.Errorf("INFRA's snapshot is still pending at %d after the move that reached it, want it recorded and gone", seq)
	}
}

// TestAnAddressReadAGapJoinsIsNotCutShortAndIsOwedForRetry: a read is cut short for the messages
// behind it, and owed again for its own reasons when it fails, only where every reason it is made
// for is one made where no sequence gap stands; one that a gap joins is the catch-up the gap calls
// for. INFRA's address is typed and read at 10, and its daemon answers the take-over's address
// read busy (takeOverAfterTheRelease), so the cursor owes the address read. A minute on, INFRA's
// message at 13 comes past a gap and makes the read, for the address and the gap; the daemon
// accepts it and holds its answer back while stateKeepWaiting+2 more messages wait on INFRA's
// runner behind it, and then answers busy. The read is recorded, failed, under the address with
// both its reasons, and no cut is logged: it was in flight until the answer. The cursor owes it for
// retry, and the gap the messages behind it call for after that, and the message at 13 holds it.
func TestAnAddressReadAGapJoinsIsNotCutShortAndIsOwedForRetry(t *testing.T) {
	t.Parallel()
	rig, daemons, _, _ := takeOverAfterTheRelease(t, busyAnswer, heldAnswer)
	rig.awaitWholeReadsOf("INFRA", 2)
	rig.drained("INFRA")
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonAddress}) {
		t.Fatalf("control: INFRA's cursor after the busy answer is %s, want it owing the address read", c)
	}

	rig.clock.advance(ReadRetryAfter + time.Second)
	rig.publishMove(13)
	request := rig.awaitRequests(daemons.taken, 3)[2]
	behind := stateKeepWaiting + 2
	for seq := 14; seq < 14+behind; seq++ {
		rig.publishMove(seq)
	}
	rig.waitFor(20*time.Second, func() bool { return rig.waitingOn("INFRA") == 1+behind }, func() string {
		return fmt.Sprintf("%d of INFRA's messages wait on its runner, want the message at 13, whose read is in flight, and the %d behind it", rig.waitingOn("INFRA"), behind)
	})
	rig.mustPublishSnapshot("INFRA", busyAnswer(request)...)
	reads := rig.awaitWholeReadsOf("INFRA", 3)
	rig.settledHolding(1)

	requireWholeRead(t, reads[2], ReadReasonAddress, false)
	requireFailedWith(t, "the read the address and the gap joined", reads[2], ErrSnapshotBusy)
	if line := rig.wholeReadLinesOf("INFRA", 3)[2]; line["reasons"] != ReadReasonAddress+","+ReadReasonGap {
		t.Errorf("the read's line = %v, want it made for the address and the gap", line)
	}
	if cut := rig.logRecords(cutReadLine); len(cut) != 0 {
		t.Errorf("the cut lines are %v, want none: a read a gap joins is never cut short", cut)
	}
	if c := cursorOf(t, rig.database, "INFRA"); !slices.Equal(c.readReasons, []string{ReadReasonRetry, ReadReasonGap}) || c.readHolder == nil {
		t.Errorf("INFRA's cursor is %s, want it owing the read for retry, then the gap the messages behind it call for, held by the message at 13", c)
	}
}

// awaitQueuedBehind waits for a backend to queue behind a lock holder's transaction owns
// (storetest.LockWaiters), and fails the test where done answers first: what it waits for, which
// what names, never waited for holder.
func awaitQueuedBehind[T any](t *testing.T, holder pgx.Tx, what string, done <-chan T) {
	t.Helper()
	testwait.Until(t, what+" to wait for the open transaction", func() (int, bool) {
		select {
		case answer := <-done:
			t.Fatalf("%s answered (%v) while the transaction it must wait for was open", what, answer)
		default:
		}
		waiting, err := storetest.LockWaiters(context.Background(), holder)
		if err != nil {
			t.Fatalf("count the backends behind the open transaction: %v", err)
		}
		return waiting, waiting > 0
	})
}

// TestAPutWhileASnapshotProjectAppliesWaitsForIt: a write of a project's setting and a write of its
// observations take turns, whatever rows the project has (lockReadSourceWrite, readSource). A
// project recorded from its snapshot has no setting row whose lock a write could wait on.
//   - OSSV's cursor follows the bus at 10: a transaction opens as an apply opens (lockPosition)
//     and moves the cursor to 11. A PUT naming an address waits for it, and then resets the cursor
//     it committed: it follows no daemon, and the store it held is recorded as the bus's.
//   - LINUX has no cursor yet: a transaction opens as a whole read's record opens (lockCursor),
//     which inserts one, and records a snapshot read on it, following the bus at 10. A PUT waits
//     for it, finds the cursor it committed, and resets it so. A PUT that did not wait would find no
//     cursor and leave the read's cursor following the bus beside an address.
//   - BET: a write of its setting opens and writes an address. A transaction that opens as an
//     apply opens waits for it, and reads the address it committed.
func TestAPutWhileASnapshotProjectAppliesWaitsForIt(t *testing.T) {
	t.Parallel()
	const address = "http://daemon.internal.example"
	database := storetest.Open(t)
	actor := model.Actor{Kind: "user", ID: "alice@example.com"}
	put := func(project string) <-chan error {
		done := make(chan error, 1)
		go func() {
			_, err := PutSettings(context.Background(), database.Pool, project, address, actor)
			done <- err
		}()
		return done
	}
	begin := func(t *testing.T) pgx.Tx {
		t.Helper()
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("open a transaction: %v", err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	followsTheBus := func(c cursor) cursor {
		run, seq, store := rigRun, int64(10), rigStateID
		c.exists, c.stateURL, c.run, c.lastSeq, c.stateID = true, BusIdentity, &run, &seq, &store
		return c
	}
	requireResetFromTheBus := func(t *testing.T, project string) {
		t.Helper()
		if c := cursorOf(t, database, project); c.stateURL != "" || c.lastSeq != nil || c.previousStateID == nil ||
			*c.previousStateID != rigStateID || c.previousStateURL == nil || *c.previousStateURL != BusIdentity {
			t.Errorf("%s's cursor after the PUT is %s, want it reset: following no daemon, with the store it held recorded as the bus's", project, c)
		}
	}

	t.Run("an apply of a cursor that follows the bus", func(t *testing.T) {
		seedProject(t, database, "OSSV")
		if _, err := database.Pool.Exec(t.Context(), `
			insert into legion_event_cursors (project, state_url, run, last_seq, state_id) values ('OSSV', $1, $2, 10, $3)
		`, BusIdentity, rigRun, rigStateID); err != nil {
			t.Fatalf("write OSSV's cursor: %v", err)
		}
		apply := begin(t)
		source, current, found, err := lockPosition(t.Context(), apply, "OSSV")
		if err != nil || !found || source.StateURL != "" || !current.follows(BusIdentity) {
			t.Fatalf("OSSV's position is %+v, %+v (found %v, %v), want the bus followed", source, current, found, err)
		}
		done := put("OSSV")
		awaitQueuedBehind(t, apply, "the PUT of OSSV", done)
		if _, err := apply.Exec(t.Context(), `update legion_event_cursors set last_seq = 11 where project = 'OSSV'`); err != nil {
			t.Fatalf("move OSSV's cursor: %v", err)
		}
		if err := apply.Commit(t.Context()); err != nil {
			t.Fatalf("commit the apply of OSSV: %v", err)
		}
		if err := <-done; err != nil {
			t.Fatalf("PUT OSSV's setting: %v", err)
		}
		requireResetFromTheBus(t, "OSSV")
	})

	t.Run("a read's record that gives the project its cursor", func(t *testing.T) {
		seedProject(t, database, "LINUX")
		record := begin(t)
		source, current, found, err := lockCursor(t.Context(), record, "LINUX")
		if err != nil || !found || source.StateURL != "" || !current.exists {
			t.Fatalf("LINUX's locked cursor is %+v, %+v (found %v, %v), want one inserted for a project with no address", source, current, found, err)
		}
		done := put("LINUX")
		awaitQueuedBehind(t, record, "the PUT of LINUX", done)
		if err := writeCursor(t.Context(), record, "LINUX", followsTheBus(current)); err != nil {
			t.Fatalf("write LINUX's cursor: %v", err)
		}
		if err := record.Commit(t.Context()); err != nil {
			t.Fatalf("commit the record of LINUX's read: %v", err)
		}
		if err := <-done; err != nil {
			t.Fatalf("PUT LINUX's setting: %v", err)
		}
		requireResetFromTheBus(t, "LINUX")
	})

	t.Run("an apply while a write of the setting is open", func(t *testing.T) {
		seedProject(t, database, "BET")
		write := begin(t)
		if err := write.QueryRow(t.Context(), lockReadSourceWrite, "BET").Scan(nil); err != nil {
			t.Fatalf("take BET's read-source lock: %v", err)
		}
		if _, _, err := writeSetting(t.Context(), write, "BET", address, []byte(`{"kind":"user","id":"alice@example.com"}`)); err != nil {
			t.Fatalf("write BET's setting: %v", err)
		}
		type position struct {
			source ReadSource
			err    error
		}
		done := make(chan position, 1)
		go func() {
			tx, err := database.Pool.Begin(context.Background())
			if err != nil {
				done <- position{err: err}
				return
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			source, _, _, err := lockPosition(context.Background(), tx, "BET")
			done <- position{source: source, err: err}
		}()
		awaitQueuedBehind(t, write, "the apply of BET", done)
		if err := write.Commit(t.Context()); err != nil {
			t.Fatalf("commit BET's setting: %v", err)
		}
		if got := <-done; got.err != nil || got.source.StateURL != address {
			t.Errorf("the apply read BET's source %+v (%v), want the address the write committed", got.source, got.err)
		}
	})
}

// TestARetiringRecordAndAMessageJudgedBesideTheRunnerTakeTurns: the record of a good snapshot read
// that retires the project's typed address and a message judged beside the project's runner
// (judgeCrowded) both lock the project's position, and both complete. INFRA's address is typed,
// and its cursor follows it at 10 in the rig's store. A transaction opens as such a record opens
// (lockRecord, retiring), and a second opens beside it as judgeCrowded opens (lockCursor) and then
// commits. The second waits for the first, which retires the address and commits: neither is
// aborted as a deadlock (40P01), and the address is retired. A record that opened as lockCursor
// alone would share the address's row (`for share`) with the second, which would wait on the
// cursor the record holds while the record waited to update that row.
func TestARetiringRecordAndAMessageJudgedBesideTheRunnerTakeTurns(t *testing.T) {
	t.Parallel()
	const address = "http://daemon.internal.example"
	database := storetest.Open(t)
	seedTypedProject(t, database, "INFRA", address)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into legion_event_cursors (project, state_url, run, last_seq, state_id) values ('INFRA', $1, $2, 10, $3)
	`, address, rigRun, rigStateID); err != nil {
		t.Fatalf("write INFRA's cursor: %v", err)
	}
	record, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("open the record's transaction: %v", err)
	}
	t.Cleanup(func() { _ = record.Rollback(context.Background()) })
	source, current, found, err := lockRecord(t.Context(), record, "INFRA", true)
	if err != nil || !found || !source.typed() || !current.follows(address) {
		t.Fatalf("INFRA's position under the record is %+v, %+v (found %v, %v), want its typed address followed", source, current, found, err)
	}
	done := make(chan error, 1)
	go func() {
		tx, err := database.Pool.Begin(context.Background())
		if err != nil {
			done <- err
			return
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, _, _, err := lockCursor(context.Background(), tx, "INFRA"); err != nil {
			done <- err
			return
		}
		done <- tx.Commit(context.Background())
	}()
	awaitQueuedBehind(t, record, "the crowded judgement of INFRA", done)
	if retired, err := retireAddress(t.Context(), record, "INFRA"); err != nil || !retired {
		t.Fatalf("retire INFRA's address while the crowded judgement waits: retired %v, %v", retired, err)
	}
	if err := record.Commit(t.Context()); err != nil {
		t.Fatalf("commit the record: %v", err)
	}
	if err := <-done; err != nil {
		t.Errorf("the crowded judgement of INFRA: %v, want it to lock the position once the record committed", err)
	}
	if retiredAt(t, database, "INFRA") == nil {
		t.Errorf("INFRA's address is typed after the record committed, want it retired")
	}
}

// TestADeleteForgetsASnapshotRecordedProject: a delete forgets the project's daemon, and the
// project's next state message, from the same store and with no boot, makes a starting read, so a
// project whose daemon runs is recorded again with no write.
//   - OSSV has no address and is recorded from its snapshot. The delete forgets it: its cursor
//     follows no daemon and keeps no store, readers take OSSV as not configured, and a second
//     delete finds nothing to forget. A minute on, OSSV's daemon moves, and the message, of the
//     store the cursor held, makes a starting read of the bus, which records OSSV again.
//   - INFRA's address was typed, and its first read retired it. The delete deletes the address and
//     forgets the daemon as for OSSV, and INFRA's next message is read from the bus.
//   - QUIET is a project with nothing to forget: no address, and no cursor.
func TestADeleteForgetsASnapshotRecordedProject(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	rig.acceptBound = 20 * time.Second
	daemons := rig.snapshotDaemons()
	address := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedTypedProject(t, rig.database, "INFRA", address.URL)
	seedProject(t, rig.database, "OSSV")
	seedProject(t, rig.database, "QUIET")
	for _, project := range []string{"INFRA", "OSSV"} {
		daemons.answer(project, wholeAnswer(t, daemonState(project, 10, planning(project)), 10, 1))
	}
	rig.start()
	rig.publish("OSSV", change(11, "OSSV-1", moved("phase", "implementing")))
	rig.awaitWholeReads(2)
	rig.settled()
	if retiredAt(t, rig.database, "INFRA") == nil {
		t.Fatalf("INFRA's address is typed after its daemon answered its starting read, want it retired")
	}

	for _, project := range []string{"OSSV", "INFRA"} {
		if deleted, err := DeleteSettings(t.Context(), rig.database.Pool, project); err != nil || !deleted {
			t.Fatalf("delete %s's daemon: deleted %v, %v", project, deleted, err)
		}
		if c := cursorOf(t, rig.database, project); c.stateURL != "" || c.stateID != nil || c.lastSeq != nil || c.previousStateID != nil ||
			len(c.foreignStateIDs) != 0 || c.readOwed {
			t.Errorf("%s's cursor after the delete is %s, want it to follow no daemon, keep no store and record none", project, c)
		}
		if isConfigured(t, rig.database, project) {
			t.Errorf("%s reads as configured after the delete, want not configured", project)
		}
		if deleted, err := DeleteSettings(t.Context(), rig.database.Pool, project); err != nil || deleted {
			t.Errorf("a second delete of %s answered deleted %v, %v, want nothing to forget", project, deleted, err)
		}
	}
	if _, err := GetSettings(t.Context(), rig.database.Pool, "INFRA"); !errors.Is(err, ErrNoSettings) {
		t.Errorf("INFRA's setting after the delete reads %v, want none", err)
	}
	if deleted, err := DeleteSettings(t.Context(), rig.database.Pool, "QUIET"); err != nil || deleted {
		t.Errorf("the delete of QUIET answered deleted %v, %v, want nothing to forget", deleted, err)
	}

	rig.clock.advance(ReadRetryAfter + time.Second)
	daemons.answer("OSSV", wholeAnswer(t, daemonState("OSSV", 12, inPhaseOf("OSSV", "testing")), 12, 1))
	daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", 11, inPhase("implementing")), 11, 1))
	rig.publish("OSSV", change(12, "OSSV-1", moved("phase", "testing")))
	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	rig.settled()
	for project, seq := range map[string]int64{"OSSV": 12, "INFRA": 11} {
		reads := wholeReadsOf(t, rig.database, project)
		if len(reads) != 2 {
			t.Errorf("%s's whole reads are %v, want its first starting read and the one after the delete", project, reads)
			continue
		}
		requireWholeRead(t, reads[1], ReadReasonStart, true)
		if c := cursorOf(t, rig.database, project); c.stateURL != BusIdentity || c.lastSeq == nil || *c.lastSeq != seq {
			t.Errorf("%s's cursor is %s, want it to follow the bus at %d", project, c, seq)
		}
		if !isConfigured(t, rig.database, project) {
			t.Errorf("%s reads as not configured after its daemon was read again, want configured", project)
		}
	}
	if forgotten := rig.logRecords(forgottenLine); len(forgotten) != 0 {
		t.Errorf("messages dropped as the daemon's the setting named before: %v, want none", forgotten)
	}
	if got := history(t, rig.database, "OSSV", "OSSV-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"implementing"`, `"testing"`}) {
		t.Errorf("OSSV-1's phase history is %v, want planning, implementing and testing", got)
	}
	if served := address.served(); served != 0 {
		t.Errorf("INFRA's address served %d reads, want none: its daemon answered every request", served)
	}
}

// TestAMessageOfTheStoreAnEarlierBuildsDeleteRecordedIsRecordedFromItsSnapshot: a delete made by a
// Dispatch of an earlier build reset the cursor and kept the store the deleted address had named as
// the daemon the setting named before (previousStateID), which a delete of this build clears. With
// no address the project's source is the bus, so the next message of that store, which is no boot,
// is not dropped as that daemon's: it calls for the project's starting read, which its daemon
// answers, and the project is recorded again with no write. The state such a delete leaves is made
// here by this build's write of another URL, which records the store and the URL as that reset
// recorded them, and a delete of the row that writes nothing else.
func TestAMessageOfTheStoreAnEarlierBuildsDeleteRecordedIsRecordedFromItsSnapshot(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	rig.acceptBound = 20 * time.Second
	daemons := rig.snapshotDaemons()
	address := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedTypedProject(t, rig.database, "INFRA", address.URL)
	daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", 10, planning("INFRA")), 10, 1))
	rig.start()
	rig.awaitWholeReads(1)
	rig.settled()

	other := newFakeDaemon(t, "")
	if _, err := PutSettings(t.Context(), rig.database.Pool, "INFRA", other.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
		t.Fatalf("name another daemon of INFRA: %v", err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `delete from legion_settings where project = 'INFRA'`); err != nil {
		t.Fatalf("delete INFRA's setting as an earlier build's delete deletes it: %v", err)
	}
	if c := cursorOf(t, rig.database, "INFRA"); c.stateURL != "" || c.stateID != nil || c.previousStateID == nil || *c.previousStateID != rigStateID {
		t.Fatalf("control: INFRA's cursor is %s, want it to follow no daemon with the store %s recorded as the daemon the setting named before", c, rigStateID)
	}

	daemons.answer("INFRA", wholeAnswer(t, daemonState("INFRA", 11, inPhase("implementing")), 11, 1))
	rig.publish("INFRA", change(11, "INFRA-1", moved("phase", "implementing")))
	// The message holds the starting read until the minute of the read before it has passed. The
	// hold's hand-back is armed only once the batch that owes the read commits, which can be after
	// any fixed move of the clock, so the clock moves to whatever the rig armed, once it is quiet.
	if !rig.runUntil(func() bool { return len(wholeReadsOf(t, rig.database, "INFRA")) >= 2 }, 2*ReadRetryAfter, 30*time.Second) {
		t.Fatalf("INFRA's message never made its starting read: its whole reads are %v", wholeReadsOf(t, rig.database, "INFRA"))
	}
	rig.settled()

	if forgotten := rig.logRecords(forgottenLine); len(forgotten) != 0 {
		t.Errorf("messages dropped as the daemon's the setting named before: %v, want none: INFRA has no address", forgotten)
	}
	reads := wholeReadsOf(t, rig.database, "INFRA")
	if len(reads) != 2 {
		t.Fatalf("INFRA's whole reads are %v, want its first starting read and the one its message called for", reads)
	}
	requireWholeRead(t, reads[1], ReadReasonStart, true)
	if c := cursorOf(t, rig.database, "INFRA"); c.stateURL != BusIdentity || c.lastSeq == nil || *c.lastSeq != 11 {
		t.Errorf("INFRA's cursor is %s, want it to follow the bus at 11", c)
	}
	if !isConfigured(t, rig.database, "INFRA") {
		t.Errorf("INFRA reads as not configured after its daemon answered, want configured")
	}
	if got := history(t, rig.database, "INFRA", "INFRA-1", FieldPhase); !slices.Equal(got, []string{`"planning"`, `"implementing"`}) {
		t.Errorf("INFRA-1's phase history is %v, want planning, then implementing", got)
	}
	if served := other.served(); served != 0 {
		t.Errorf("the deleted address served %d reads, want none", served)
	}
}

// TestATakeOverQueuesASnapshotRecordedProjectsStartingPoint: a take-over queues the starting point
// of each project with an address and of each whose cursor follows the bus (readSourceProjects), so
// a project recorded from its snapshot whose read is owed and due, and held by no message, is read
// at the take-over, as a project with an address is. OSSV and QUIETBUS have no address and are
// recorded from their snapshots. While no intake runs, OSSV's read is owed for retry, held by no
// message; QUIETBUS owes nothing. A minute on, a second intake takes over: it reads OSSV for retry,
// and does not read QUIETBUS.
func TestATakeOverQueuesASnapshotRecordedProjectsStartingPoint(t *testing.T) {
	t.Parallel()
	rig := newIntakeRig(t)
	rig.acceptBound = 20 * time.Second
	daemons := rig.snapshotDaemons()
	for _, project := range []string{"OSSV", "QUIETBUS"} {
		seedProject(t, rig.database, project)
		daemons.answer(project, wholeAnswer(t, daemonState(project, 10, planning(project)), 10, 1))
	}
	rig.start()
	for _, project := range []string{"OSSV", "QUIETBUS"} {
		rig.publish(project, change(11, project+"-1", moved("phase", "implementing")))
	}
	rig.awaitWholeReads(2)
	rig.settled()
	rig.stop()
	if _, err := rig.database.Pool.Exec(t.Context(), `
		update legion_event_cursors set read_reasons = '{retry}', read_holder = null, read_holds = 0 where project = 'OSSV'
	`); err != nil {
		t.Fatalf("owe OSSV's read for retry: %v", err)
	}

	rig.clock.advance(ReadRetryAfter + time.Second)
	rig.start()
	reads := rig.awaitWholeReadsOf("OSSV", 2)
	requireWholeRead(t, reads[1], ReadReasonRetry, true)
	rig.drained("OSSV")
	rig.drained("QUIETBUS")
	if c := cursorOf(t, rig.database, "OSSV"); c.readOwed || c.stateURL != BusIdentity {
		t.Errorf("OSSV's cursor after the take-over's read is %s, want it to follow the bus and owe nothing", c)
	}
	if reads := wholeReadsOf(t, rig.database, "QUIETBUS"); len(reads) != 1 {
		t.Errorf("QUIETBUS's whole reads are %v, want its starting read alone: it owes nothing", reads)
	}
}

// TestTheReadSourceStateTable is the read source of a project, row by row (S1 to S12), each on the
// rig's intake with real NATS and real Postgres: a project with no address, a typed one or a
// retired one, and what its daemon answers the snapshot request with. Each row's project is seeded
// once the intake has taken over, and its first state message makes the read (ReadReasonStart),
// but S3's second row, whose good read comes first and whose gap read then fails. Each row checks
// what Dispatch does (the read, its transport, its failure, what the project's address served, the
// address's retirement) and what a reader takes (configured, and whether the setting's GET answers
// null: no address, or a retired one). S12 then publishes parts of an answer no read waits for.
func TestTheReadSourceStateTable(t *testing.T) {
	t.Parallel()
	const bound = 3 * time.Second
	rig := newIntakeRig(t)
	rig.transferBound = bound
	daemons := rig.snapshotDaemons()
	rig.start()

	state := func(project string) string { return daemonState(project, 10, planning(project)) }
	whole := func(project string) snapshotAnswer { return wholeAnswer(t, state(project), 10, 2) }
	another := daemonState("ANOTHER", 10, planning("ANOTHER"))
	anotherPieces := gzipPieces(t, strings.NewReader(another), 1)
	type row struct {
		name, project string
		// address is the project's address as the row seeds it: "", "typed" or "retired".
		address string
		// answer is what the project's daemon answers each request with, nil for nothing.
		answer snapshotAnswer
		// before runs ahead of the row's message, once the project is seeded, and answers the whole
		// reads of the project it recorded: S3's good read.
		before func(t *testing.T, project string) int
		// seq is the sequence of the row's message, 11 where 0.
		seq int
		// fails is each failure the row's read names, none for a good read; transport the one its
		// line names; served how many reads the project's address served.
		fails     []error
		transport string
		served    int
		// configured is whether a reader takes the project as configured after the row's read,
		// getNull whether the setting's GET answers null, and retired whether the address is
		// retired. A good read leaves the cursor following the address, or the bus where there is
		// none.
		configured, getNull, retired bool
		// passTransfer is whether the row's answer never ends, so the test moves the rig's clock past
		// the read's transfer bound once the read has armed it (passSpan).
		passTransfer bool
	}
	rows := []row{
		{name: "S3: an error after a good read, which leaves the project configured", project: "TABLES3B",
			before: func(t *testing.T, project string) int {
				daemons.answer(project, whole(project))
				rig.publish(project, change(11, project+"-1", moved("phase", "implementing")))
				rig.awaitWholeReadsOf(project, 1)
				rig.settled()
				rig.clock.advance(ReadRetryAfter + time.Second)
				return 1
			},
			answer: busyAnswer,
			seq:    13, fails: []error{ErrSnapshotAnswerError, ErrSnapshotBusy}, transport: transportSnapshot, configured: true, getNull: true},
		{name: "S1: no address, every part", project: "TABLES1", answer: nil, transport: transportSnapshot, configured: true, getNull: true},
		{name: "S2: no address, no part 0", project: "TABLES2", fails: []error{ErrSnapshotNotAccepted}, transport: transportSnapshot, getNull: true},
		{name: "S3: no address, an error, with no good read before", project: "TABLES3",
			answer: func(request snapshotRequestSeen) []map[string]any {
				return []map[string]any{partZero(request, rigRun), errorAnswer(request, rigRun, "the state route answered 500 Internal Server Error")}
			},
			fails: []error{ErrSnapshotAnswerError}, transport: transportSnapshot, getNull: true},
		{name: "S4: a typed address, every part", project: "TABLES4", address: "typed", transport: transportSnapshot,
			configured: true, getNull: true, retired: true},
		{name: "S5: a typed address, no part 0", project: "TABLES5", address: "typed", answer: nil, transport: transportAddress,
			served: 1, configured: true},
		{name: "S6: a typed address, part 0 and then no last part", project: "TABLES6", address: "typed",
			answer: heldAnswer, passTransfer: true,
			fails: []error{ErrSnapshotIncomplete}, transport: transportSnapshot, configured: true},
		{name: "S7: a typed address, a snapshot of another project", project: "TABLES7", address: "typed",
			answer: func(request snapshotRequestSeen) []map[string]any {
				return append([]map[string]any{partZero(request, rigRun)}, bodyMessages(request, rigRun, anotherPieces, len(another), 10)...)
			},
			fails: []error{ErrStateOfAnotherProject}, transport: transportSnapshot, configured: true},
		{name: "S8: a retired address, every part", project: "TABLES8", address: "retired", transport: transportSnapshot,
			configured: true, getNull: true, retired: true},
		{name: "S9: a retired address, no part 0", project: "TABLES9", address: "retired", answer: nil, transport: transportAddress,
			served: 1, configured: true, getNull: true, retired: true},
		{name: "S10: no address, parts out of order", project: "TABLES10", answer: partsAnswer(t, state("TABLES10"), 10, 2, 0, 0, 2, 1),
			fails: []error{ErrSnapshotPartOutOfOrder}, transport: transportSnapshot, getNull: true},
		{name: "S11: a typed address, bytes past ResponseLimit", project: "TABLES11", address: "typed",
			answer: partsAnswer(t, state("TABLES11"), 10, 2, ResponseLimit+1, 0, 1, 2), fails: []error{responseTooLarge{size: ResponseLimit + 1, declared: true}},
			transport: transportSnapshot, configured: true},
	}
	// A row whose daemon answers every part, and names no answer of its own, answers its project's
	// whole state; a row of no part 0 answers nothing.
	for i := range rows {
		if rows[i].answer == nil && rows[i].fails == nil && rows[i].transport == transportSnapshot {
			rows[i].answer = whole(rows[i].project)
		}
	}
	for _, row := range rows {
		seedProject(t, rig.database, row.project)
		var address *fakeDaemon
		switch row.address {
		case "typed":
			address = newFakeDaemon(t, state(row.project))
			seedTypedProject(t, rig.database, row.project, address.URL)
		case "retired":
			address = newFakeDaemon(t, state(row.project))
			seedLegionProject(t, rig.database, row.project, address.URL)
		}
		retiredBefore := retiredAt(t, rig.database, row.project)
		earlier := 0
		if row.before != nil {
			earlier = row.before(t, row.project)
		}
		daemons.answer(row.project, row.answer)
		seq := row.seq
		if seq == 0 {
			seq = 11
		}
		armed := rig.clock.spans(bound)
		rig.publish(row.project, change(seq, row.project+"-1", moved("phase", "implementing")))
		if row.passTransfer {
			rig.passSpan(bound, armed, row.name+": the transfer bound")
		}
		reads := rig.awaitWholeReadsOf(row.project, earlier+1)
		read := reads[len(reads)-1]
		if row.fails == nil {
			if !read.ok {
				t.Errorf("%s: the read is %s, want a good one", row.name, read)
			}
		} else {
			requireFailedWith(t, row.name, read, row.fails...)
		}
		lines := rig.wholeReadLinesOf(row.project, earlier+1)
		if line := lines[len(lines)-1]; line["transport"] != row.transport {
			t.Errorf("%s: the read's line = %v, want transport %s", row.name, line, row.transport)
		}
		if address != nil && address.served() != row.served {
			t.Errorf("%s: the project's address served %d reads, want %d", row.name, address.served(), row.served)
		}
		if got := isConfigured(t, rig.database, row.project); got != row.configured {
			t.Errorf("%s: the project reads as configured %v, want %v", row.name, got, row.configured)
		}
		if got := getAnswersNull(t, rig.database, row.project); got != row.getNull {
			t.Errorf("%s: the setting's GET answers null %v, want %v", row.name, got, row.getNull)
		}
		retired := retiredAt(t, rig.database, row.project)
		if (retired != nil) != row.retired {
			t.Errorf("%s: the address retired at %v, want retired %v", row.name, retired, row.retired)
		}
		if retiredBefore != nil && (retired == nil || !retired.Equal(*retiredBefore)) {
			t.Errorf("%s: the address retired at %v, want it left at %v", row.name, retired, *retiredBefore)
		}
		if row.fails == nil {
			identity := BusIdentity
			if address != nil {
				identity = address.URL
			}
			if c := cursorOf(t, rig.database, row.project); c.stateURL != identity || c.stateID == nil {
				t.Errorf("%s: the cursor is %s, want it to follow %s with a store", row.name, c, identity)
			}
		}
	}

	// S12: parts of an answer no read waits for: a late part 0 and a late body part of S1's project,
	// for a request this process never made. Each is acknowledged, the first logged, and nothing is
	// recorded.
	late := snapshotRequestSeen{project: "TABLES1", id: uuid.NewString()}
	readsBefore := len(wholeReadsOf(t, rig.database, "TABLES1"))
	rowsBefore := storedRows(t, rig.database, "TABLES1")
	rig.mustPublishSnapshot("TABLES1", partZero(late, rigRun))
	rig.mustPublishSnapshot("TABLES1", bodyMessages(late, rigRun, gzipPieces(t, strings.NewReader(state("TABLES1")), 1), len(state("TABLES1")), 10)...)
	stored := rig.lastStreamSeq()
	rig.waitFor(10*time.Second, func() bool { return ackedPast(rig, stored) },
		func() string { return fmt.Sprintf("the late parts are not acknowledged: %+v", rig.consumerInfo()) })
	lateLines := slices.DeleteFunc(rig.awaitLogRecords(latePartLine, 1), func(line map[string]any) bool { return line["project"] != "TABLES1" })
	if len(lateLines) != 1 || lateLines[0]["request"] != late.id {
		t.Errorf("S12: the late parts of TABLES1 logged %v, want one line naming the request %s", lateLines, late.id)
	}
	if reads := wholeReadsOf(t, rig.database, "TABLES1"); len(reads) != readsBefore {
		t.Errorf("S12: TABLES1's whole reads are %v, want the %d before the late parts", reads, readsBefore)
	}
	if rows := storedRows(t, rig.database, "TABLES1"); !slices.Equal(rows, rowsBefore) {
		t.Errorf("S12: TABLES1's stored rows are %v, want %v: a late part records nothing", rows, rowsBefore)
	}
}

// ackedPast reports whether the intake's durable has delivered the stream through seq and holds no
// message of it unacknowledged but the ones the rig holds parked: the failed reads of the state
// table leave their messages parked, which keep the durable's ack floor below them.
func ackedPast(rig *intakeRig, seq uint64) bool {
	info := rig.consumerInfo()
	return info.Delivered.Stream >= seq && info.NumPending == 0 && info.NumAckPending == len(rig.parked())
}
