package architecture

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type headCounter struct {
	next  http.Handler
	heads atomic.Int64

	mu       sync.Mutex
	statuses map[int64]int
}

// answerHeadWith makes the head lookup of number (the first is 1) answer status in place of next.
func (c *headCounter) answerHeadWith(number int64, status int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.statuses == nil {
		c.statuses = map[int64]int{}
	}
	c.statuses[number] = status
}

func (c *headCounter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/commits/") {
		number := c.heads.Add(1)
		c.mu.Lock()
		status := c.statuses[number]
		c.mu.Unlock()
		if status != 0 {
			writeStatus(w, status)
			return
		}
	}
	c.next.ServeHTTP(w, r)
}

// allRequests counts every request a process sends GitHub.
type allRequests struct {
	next     http.Handler
	requests atomic.Int64
}

func (c *allRequests) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.requests.Add(1)
	c.next.ServeHTTP(w, r)
}

// countedProcesses is twoProcesses with a count of the head lookups both processes send.
func countedProcesses(t *testing.T, branch *movingBranch) (a, b *Importer, database *store.Store, heads *headCounter) {
	t.Helper()
	heads = &headCounter{next: branch.handler()}
	client := newGitHubClient(t, heads)
	database = storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
		values ('CORE', 'legion/arch', 'main', 11, '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	a, b = NewImporter(database, client, events.NewBroker()), NewImporter(database, client, events.NewBroker())
	t.Cleanup(a.Close)
	t.Cleanup(b.Close)
	return a, b, database, heads
}

func sourceState(t *testing.T, database *store.Store) (owed bool, failures int, retryInSeconds *float64) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select read_owed_at is not null, read_failures, extract(epoch from read_retry_at - now())::float8
		from architecture_sources where project_key = 'CORE' and repo = $1
	`, archRepo).Scan(&owed, &failures, &retryInSeconds); err != nil {
		t.Fatalf("read CORE's owed read: %v", err)
	}
	return owed, failures, retryInSeconds
}

// An end of the App's access whose mark of the sources it reaches fails is not applied: its
// transaction, which writes the end itself, rolls back, the intake hands the delivery back, and the
// redelivery marks and reads the source, which records GitHub's refusal. A mark written after the
// end's commit, and lost with it, would leave the source as it was.
func TestAnEndOfAccessWhoseMarkFailsIsAppliedAgainAndReadsItsSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if answer := syncCore(ctx, importer); answer.err != nil {
		t.Fatalf("import the source: %+v", answer)
	}
	if _, err := database.Pool.Exec(ctx, `
		create sequence refused_marks;
		create function refuse_the_first_mark() returns trigger language plpgsql as $$
		begin
			if nextval('refused_marks') = 1 then
				raise exception 'the test refuses the first mark';
			end if;
			return new;
		end $$;
		create trigger refuse_the_first_mark before update on architecture_sources
			for each row when (new.read_marks <> old.read_marks) execute function refuse_the_first_mark();
	`); err != nil {
		t.Fatalf("make the database refuse the first mark: %v", err)
	}
	fake.installationStatus = http.StatusNotFound
	pushes := startPushBus(t, importer, database)
	installation := map[string]any{"id": float64(11), "account": map[string]any{"login": "legion"}}
	arch := map[string]any{"id": float64(7), "name": "arch", "full_name": archRepo, "private": true,
		"owner": map[string]any{"login": "legion"}}
	pushes.publishGitHub(t, "installation", "end-refused-once", "end-refused-once-1",
		map[string]any{"action": "deleted", "installation": installation, "repositories": []any{arch}})
	pushes.awaitHandedOver(t)
	waitForPushWorkers(t, importer)
	if recorded := recordedImport(t, database); !strings.Contains(recorded, " failed: ") {
		t.Fatalf("after the end of access and its redelivery the source records %s; want GitHub's refusal of its read", recorded)
	}
	requireNothingOwed(t, database, "the read the redelivered end of access woke")
}

// One grant delivery the intake receives twice marks and reads its sources once: the grant's marks
// commit with the claim of its delivery.
func TestAGrantDeliveryReceivedTwiceReadsItsSourcesOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if answer := syncCore(ctx, importer); answer.err != nil {
		t.Fatalf("import the source: %+v", answer)
	}
	fake.commit = commitTwo
	pushes := startPushBus(t, importer, database)
	body := map[string]any{"action": "created", "installation": map[string]any{"id": float64(11), "account": map[string]any{"login": "legion"}},
		"repositories": []any{map[string]any{"id": float64(7), "name": "arch", "full_name": archRepo}}}
	before := countsOf(fake)
	pushes.publishGitHub(t, "installation", "grant-once", "grant-once-1", body)
	pushes.awaitHandedOver(t)
	waitForPushWorkers(t, importer)
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("the grant made %+v GitHub calls; want 1 head lookup", made)
	}
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Fatalf("after the grant the source holds %s; want %s", got, commitTwo)
	}
	pushes.publishGitHub(t, "installation", "grant-once", "grant-once-2", body)
	pushes.awaitHandedOver(t)
	waitForPushWorkers(t, importer)
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("the grant's delivery received twice made %+v GitHub calls; want 1 head lookup, the first receipt's", made)
	}
}

// A process whose read stalls past its claim, as a process that hung or lost its network does,
// gives the source to another process's read, and when it wakes it stores nothing and reads
// nothing again: one push costs two read sequences at most, the stalled one and the one that
// stored. The other process reads a newer head than the stalled read holds, so a store by the
// stalled read would show as the older commit.
func TestAFailoverReadsASourceAtMostTwiceForOnePush(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	a, b, database, heads := countedProcesses(t, branch)

	branch.holdNextHeadLookup()
	if err := a.Pushed(ctx, archRepo, "main", nil); err != nil {
		t.Fatalf("Pushed answered %v; want nil", err)
	}
	branch.waitHeld(t)
	lapseAfterOtherReadersReturn(t, a)
	branch.moveHead(commitTwo)
	drainOwed(t, b)
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Fatalf("after the other process's read the source holds %q; want %s", got, commitTwo)
	}
	branch.releaseHeld()
	waitForPushWorkers(t, a)

	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Fatalf("after the stalled read woke the source holds %q; want %s: the stalled read, whose claim the other process took, stored its older head", got, commitTwo)
	}
	if got := heads.heads.Load(); got != 2 {
		t.Fatalf("one push across a stalled process cost %d head lookups; want 2: the stalled read's and the one that stored", got)
	}
	if got := syncedEvents(t, database); got != 1 {
		t.Fatalf("one push across a stalled process appended %d architecture.synced events; want 1", got)
	}
	requireNothingOwed(t, database, "both reads")
}

func syncedEvents(t *testing.T, database *store.Store) int {
	t.Helper()
	synced := 0
	for _, event := range projectEvents(t, database) {
		if strings.HasPrefix(event, "architecture.synced ") {
			synced++
		}
	}
	return synced
}

// A read GitHub does not answer leaves its source owed and waits: 1 minute after the first such
// read and 2 after the second, by the database's clock; no wake reads the source before then. Once
// GitHub answers, the read clears the owed read and the backoff.
func TestAReadGitHubFailsBacksOffThenReadsOnceGitHubAnswers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), treeStatus: http.StatusBadGateway}
	importer, database := newImporterFixture(t, fake)
	pushImport(t, importer)
	requireBackoff := func(what string, failures int, wait time.Duration) {
		t.Helper()
		owed, got, retry := sourceState(t, database)
		if !owed || got != failures || retry == nil ||
			*retry < (wait-10*time.Second).Seconds() || *retry > wait.Seconds()+1 {
			t.Fatalf("after %s the source is owed %t with %d failed reads and its retry %v s away; want owed, %d, and about %v",
				what, owed, got, retry, failures, wait)
		}
		before := countsOf(fake)
		drainOwed(t, importer)
		if made := countsOf(fake).since(before); made != (gitHubCounts{}) {
			t.Fatalf("a wake before the retry time after %s made %+v GitHub calls; want none", what, made)
		}
		if _, err := database.Pool.Exec(ctx, `update architecture_sources set read_retry_at = now() - interval '1 second'`); err != nil {
			t.Fatalf("reach the retry time: %v", err)
		}
	}
	requireBackoff("the first read GitHub failed", 1, time.Minute)
	drainOwed(t, importer)
	requireBackoff("the second read GitHub failed", 2, 2*time.Minute)

	fake.treeStatus = 0
	drainOwed(t, importer)
	if recorded := recordedImport(t, database); recorded != commitOne {
		t.Fatalf("after GitHub answered the source records %s; want an import of %s", recorded, commitOne)
	}
	owed, failures, retry := sourceState(t, database)
	if owed || failures != 0 || retry != nil {
		t.Fatalf("after the read GitHub answered the source is owed %t with %d failed reads and retry %v; want none of them", owed, failures, retry)
	}
}

// A source whose stored repository is no owner/name GitHub allows fails on its name, before the read
// asks GitHub anything: the read records the name's failure on the row and takes the backoff, as a
// read GitHub did not answer does, and the source keeps its mark.
func TestAReadOfAMalformedRepositoryNameRecordsItBacksOffAndAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	_, database := newImporterFixture(t, fake)
	requests := &allRequests{next: fake.handler()}
	importer := NewImporter(database, newGitHubClient(t, requests), events.NewBroker())
	t.Cleanup(importer.Close)
	const malformed = "legion/arch/notes"
	if _, err := database.Pool.Exec(ctx, `
		update architecture_sources set repo = $1, read_owed_at = now(), read_marks = read_marks + 1
		where project_key = 'CORE'
	`, malformed); err != nil {
		t.Fatalf("store the repository name %q and mark the source: %v", malformed, err)
	}
	state := func() (owed bool, failures int, retry *float64, lastError string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `
			select read_owed_at is not null, read_failures, extract(epoch from read_retry_at - now())::float8, coalesce(last_error, '-')
			from architecture_sources where project_key = 'CORE'
		`).Scan(&owed, &failures, &retry, &lastError); err != nil {
			t.Fatalf("read CORE's source: %v", err)
		}
		return owed, failures, retry, lastError
	}

	drainOwed(t, importer)
	if sent := requests.requests.Load(); sent != 0 {
		t.Fatalf("the read of the source named %q sent GitHub %d requests; want none", malformed, sent)
	}
	owed, failures, retry, lastError := state()
	if !strings.Contains(lastError, malformed) || !strings.Contains(lastError, "not an owner/name GitHub allows") {
		t.Fatalf("after the read the source records the failure %q; want the failure of the name %q", lastError, malformed)
	}
	if !owed || failures != 1 || retry == nil || *retry < (time.Minute-10*time.Second).Seconds() || *retry > time.Minute.Seconds()+1 {
		t.Fatalf("after the read the source is owed %t with %d failed reads and its retry %v s away; want owed, 1, and about 1m0s", owed, failures, retry)
	}

	drainOwed(t, importer)
	if sent := requests.requests.Load(); sent != 0 {
		t.Fatalf("a wake before the retry time sent GitHub %d requests; want none", sent)
	}
	if owed, failures, _, _ := state(); !owed || failures != 1 {
		t.Fatalf("after a wake before the retry time the source is owed %t with %d failed reads; want owed and 1: the wake reads nothing before the retry time", owed, failures)
	}
}

// The hourly mark of two processes whose own clocks stand two days apart from the database's marks
// a source by the database's time, once: each process makes the mark, the second finds the source
// owed or answered already, and one read serves both. The mark counts from GitHub's last answer,
// not the last stored model, so a source whose notes GitHub refused an hour ago is not marked.
func TestTheHourlyMarkOfTwoProcessesReadsAStaleSourceOnceByTheDatabasesClock(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	fake := &fakeSource{t: t, files: validFiles()}
	a, database := newImporterFixture(t, fake)
	b := restartedImporter(t, a)
	if answer := syncCore(ctx, a); answer.err != nil {
		t.Fatalf("import the source: %+v", answer)
	}
	if _, err := database.Pool.Exec(ctx, `
		update architecture_sources set succeeded_at = now() - interval '30 hours', answered_at = now() - interval '1 hour'
	`); err != nil {
		t.Fatalf("set the source's last success 30 hours and its last answer 1 hour back: %v", err)
	}
	startA, startB := time.Now().Add(-48*time.Hour), time.Now().Add(-47*time.Hour-30*time.Minute)
	clockA, clockB := clocktest.New(startA), clocktest.New(startB)
	a.Clock, b.Clock = clockA, clockB
	done := make(chan struct{}, 2)
	for _, process := range []*Importer{a, b} {
		go func() {
			Run(ctx, process)
			done <- struct{}{}
		}()
	}
	t.Cleanup(func() {
		cancel()
		<-done
		<-done
	})
	clockA.AwaitArmedAt(t, "A's hourly mark to arm", startA.Add(time.Hour))
	clockB.AwaitArmedAt(t, "B's hourly mark to arm", startB.Add(time.Hour))
	waitForPushWorkers(t, a)
	waitForPushWorkers(t, b)
	before := countsOf(fake)
	if _, heads := fake.lookups(); heads != 1 {
		t.Fatalf("the start marks of two processes over a source GitHub answered an hour ago made %d head lookups in all; want 1, the first import's", heads)
	}

	ageSync(t, database, "25 hours")
	clockA.Advance(time.Hour)
	clockA.AwaitArmedAt(t, "A's next hourly mark to arm", startA.Add(2*time.Hour))
	clockB.Advance(time.Hour)
	clockB.AwaitArmedAt(t, "B's next hourly mark to arm", startB.Add(2*time.Hour))
	testwait.Until(t, "the read the hourly marks woke", func() (gitHubCounts, bool) {
		made := countsOf(fake).since(before)
		return made, made.heads >= 1
	})
	waitForPushWorkers(t, a)
	waitForPushWorkers(t, b)
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("the hourly marks of two processes over a source GitHub last answered 26 hours ago made %+v GitHub calls; want 1 head lookup", made)
	}
	requireNothingOwed(t, database, "the read the hourly marks woke")
}

// A push that commits while a read of its source runs, here another process's push of the moved
// head, is not cleared by that read's answer: the source stays owed, and the next read covers the
// push's mark, at the head after it.
func TestAMarkDuringAReadIsReadAgainAfterIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	a, b, database, heads := countedProcesses(t, branch)

	branch.holdNextHeadLookup()
	if err := a.Pushed(ctx, archRepo, "main", nil); err != nil {
		t.Fatalf("A's push answered %v; want nil", err)
	}
	branch.waitHeld(t)
	branch.moveHead(commitTwo)
	if err := b.Pushed(ctx, archRepo, "main", nil); err != nil {
		t.Fatalf("B's push during A's read answered %v; want nil", err)
	}
	branch.releaseHeld()
	waitForPushWorkers(t, a)
	waitForPushWorkers(t, b)

	if got := heads.heads.Load(); got != 2 {
		t.Fatalf("a push and a push during its read cost %d head lookups; want 2: the first push's read and one more for the second push", got)
	}
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Fatalf("after the reads the source holds %s; want %s, the head of the second push", got, commitTwo)
	}
	requireNothingOwed(t, database, "the read after the second push")
}

func TestAnOldSettingsSaveFencesANewImporter(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{
		commitOne:   validFiles(),
		commitTwo:   infraFiles(),
		commitThree: {"queue.md": "---\ntitle: Queue\n---\nThe new queue.\n"},
	})
	reader, other, database, heads := countedProcesses(t, branch)
	if _, err := reader.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("Refresh at A: %v", err)
	}
	waitForPushWorkers(t, reader)

	branch.moveHead(commitTwo)
	branch.holdBlobs(commitTwo)
	if err := reader.Pushed(ctx, archRepo, "main", nil); err != nil {
		t.Fatalf("mark the push of B: %v", err)
	}
	branch.waitHeld(t)
	claimState := func() (claim string, saves, marks int64) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `
			select coalesce(read_claim, ''), settings_saves, read_marks
			from architecture_sources where project_key = 'CORE' and repo = $1
		`, archRepo).Scan(&claim, &saves, &marks); err != nil {
			t.Fatalf("read the held claim: %v", err)
		}
		return
	}
	claim, saves, marks := claimState()
	if claim == "" || heads.heads.Load() != 2 {
		t.Fatalf("B is held with claim %q and %d total head reads, want its claim and two reads", claim, heads.heads.Load())
	}
	branch.moveHead(commitThree)
	saveArchitectureSourceAsOldReplica(t, database)
	afterClaim, afterSaves, afterMarks := claimState()
	other.Wake()
	waitForPushWorkers(t, other)
	if got := heads.heads.Load(); got != 2 {
		t.Errorf("while B held its claim there were %d head reads in total, want two", got)
	}
	branch.releaseHeld()
	waitForPushWorkers(t, reader)

	if got, want := projectEvents(t, database), []string{"architecture.synced " + commitOne, "architecture.synced " + commitThree}; !slices.Equal(got, want) {
		t.Errorf("architecture events = %v, want %v; B must never project after the old save", got, want)
	}
	if got := lastCommitOf(t, database, archRepo); got != commitThree {
		t.Errorf("the only follow-up must store C: got %q, want %q", got, commitThree)
	}
	if got := heads.heads.Load(); got != 3 {
		t.Errorf("total head reads = %d, want three (A, B, C)", got)
	}
	if afterClaim != claim || afterSaves != saves+1 || afterMarks != marks+1 {
		t.Errorf("old save changed claim %q to %q, generation by %d and marks by %d; want the same claim, one save and one mark",
			claim, afterClaim, afterSaves-saves, afterMarks-marks)
	}
	requireNothingOwed(t, database, "the import after the old Settings save")
}

func TestTheNormalMarkPicksUpAnIdleOldSettingsSave(t *testing.T) {
	t.Parallel()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	reader, _, database, heads := countedProcesses(t, branch)
	startReads(t, reader)
	if got := lastCommitOf(t, database, archRepo); got != commitOne {
		t.Fatalf("the first scheduled import stored %q, want %q", got, commitOne)
	}

	branch.moveHead(commitTwo)
	saveArchitectureSourceAsOldReplica(t, database)
	drainOwed(t, reader)
	if got := heads.heads.Load(); got != 1 {
		t.Fatalf("a claim-only pass read the head after an idle old Settings save: %d total reads, want one", got)
	}
	requireNothingOwed(t, database, "the idle old Settings save before the scheduled mark")

	startReads(t, reader)
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Errorf("the scheduled mark after Settings stored %q, want %q", got, commitTwo)
	}
	if got := heads.heads.Load(); got != 2 {
		t.Errorf("total head reads after the scheduled mark = %d, want two", got)
	}
	requireNothingOwed(t, database, "the scheduled import after the idle Settings save")
}

func saveArchitectureSourceAsOldReplica(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := t.Context()
	saved, err := ScanSource(database.Pool.QueryRow(ctx, `
		insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by)
		values ($1, $2, $3, true, $4, $5)
		on conflict (project_key, repo) do update set
			branch = excluded.branch,
			enabled = true,
			installation_id = excluded.installation_id,
			created_by = excluded.created_by,
			last_sync_at = null,
			last_commit = null,
			last_tree_sha = null,
			last_error = null
		returning `+SourceColumns,
		"CORE", archRepo, "main", int64(11), `{"kind":"user","id":"alice"}`))
	if err != nil || saved.LastCommit != nil || saved.Branch != "main" {
		t.Fatalf("the old Settings upsert returned %+v, %v; want main with cleared last commit", saved, err)
	}
}

// A person's sync whose read stored nothing, since its claim lapsed and a worker took the source and
// answered, answers with the worker's answer: the worker claimed the source after the person's mark,
// so its answer covers the mark, and the person's sync starts no read of its own once it is stored.
func TestAPersonsSyncAWorkerAnsweredAfterItsClaimLapsedReadsNoMore(t *testing.T) {
	t.Parallel()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles()})
	a, b, database, heads := countedProcesses(t, branch)
	branch.holdNextHeadLookup()

	answered := syncInBackground(b)
	branch.waitHeld(t)
	lapseClaims(t, database)
	drainOwed(t, a)
	if owed, _, _ := sourceState(t, database); owed {
		t.Fatal("after the worker's read the source is still owed; want the worker's answer to cover the person's mark")
	}
	branch.releaseHeld()
	answer := waitForSync(t, answered, "the person's sync")
	if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitOne || answer.source.LastError != nil {
		t.Fatalf("the person's sync answered %+v (err %v); want the worker's row at %s with no error", answer.source, answer.err, commitOne)
	}
	if got := heads.heads.Load(); got != 2 {
		t.Fatalf("the person's read and the worker's looked the head up %d times; want 2: no read once the worker's answer covers the person's mark", got)
	}
	if got := syncedEvents(t, database); got != 1 {
		t.Fatalf("%d architecture.synced events; want 1, the worker's", got)
	}
	requireNothingOwed(t, database, "the worker's answer")
}

// A person's sync whose read stored nothing reads again when the read that took the source stored
// no answer: a worker took the lapsed claim and GitHub answered its head lookup with a 502, which
// gives the claim back and keeps the source owed. That failure answers no mark, so the person's sync
// claims the source again and answers with the head it reads then, not with the failure.
func TestAPersonsSyncReadsAgainWhenTheReadThatTookItsSourceStoredNoAnswer(t *testing.T) {
	t.Parallel()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	a, b, database, heads := countedProcesses(t, branch)
	heads.answerHeadWith(2, http.StatusBadGateway)
	branch.holdNextHeadLookup()

	answered := syncInBackground(b)
	branch.waitHeld(t)
	lapseClaims(t, database)
	drainOwed(t, a)
	if owed, failures, _ := sourceState(t, database); !owed || failures != 1 {
		t.Fatalf("after the worker's failed read the source is owed %v with %d failures; want owed with 1", owed, failures)
	}
	branch.moveHead(commitTwo)
	branch.releaseHeld()
	answer := waitForSync(t, answered, "the person's sync")
	if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitTwo || answer.source.LastError != nil {
		t.Fatalf("the person's sync answered %+v (err %v); want the row at %s with no error", answer.source, answer.err, commitTwo)
	}
	if got := heads.heads.Load(); got != 3 {
		t.Fatalf("%d head lookups; want 3: the person's read, the worker's and the person's read again", got)
	}
	requireNothingOwed(t, database, "the person's read again")
}

// A read asks GitHub nothing unless its claim is its own and live, with the read's time left, and a
// read whose claim ended stores nothing: no answer, no failure and no retry time, not even when its
// give-back of the claim waited on the row past the claim's end.
func TestAReadWhoseClaimEndedAsksGitHubNothingAndStoresNothing(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (a, b *Importer, database *store.Store, branch *movingBranch, requests *allRequests, claim *readClaim) {
		t.Helper()
		branch = newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles()})
		_, b, database = twoProcesses(t, branch)
		requests = &allRequests{next: branch.handler()}
		a = NewImporter(database, newGitHubClient(t, requests), events.NewBroker())
		t.Cleanup(a.Close)
		ctx := context.Background()
		if _, _, err := a.markDue(ctx, archRepo, "main", nil); err != nil {
			t.Fatalf("mark the source: %v", err)
		}
		claim, err := a.claimOwed(ctx)
		if err != nil || claim == nil {
			t.Fatalf("claim the source: %v, %v; want a claim", claim, err)
		}
		return a, b, database, branch, requests, claim
	}
	state := func(t *testing.T, database *store.Store) (lastError *string, failures int, retry *time.Time, claimed bool) {
		t.Helper()
		if err := database.Pool.QueryRow(context.Background(), `
			select last_error, read_failures, read_retry_at, read_claim is not null from architecture_sources where project_key = 'CORE'
		`).Scan(&lastError, &failures, &retry, &claimed); err != nil {
			t.Fatalf("read the source: %v", err)
		}
		return lastError, failures, retry, claimed
	}

	t.Run("a claim another read took and answered before the read began", func(t *testing.T) {
		t.Parallel()
		a, b, database, _, requests, claim := setup(t)
		lapseClaims(t, database)
		drainOwed(t, b)
		requireNothingOwed(t, database, "the other process's read")
		a.readClaimed(claim)
		if got := requests.requests.Load(); got != 0 {
			t.Fatalf("the read of a claim another read took sent GitHub %d requests; want none", got)
		}
		if got := syncedEvents(t, database); got != 1 {
			t.Fatalf("%d architecture.synced events; want 1, the other process's", got)
		}
	})
	t.Run("a claim whose read time passed before the read began", func(t *testing.T) {
		t.Parallel()
		a, b, database, _, requests, claim := setup(t)
		if _, err := database.Pool.Exec(context.Background(),
			`update architecture_sources set read_claim_until = now() + interval '2 minutes'`); err != nil {
			t.Fatalf("age the claim as a pause after it would: %v", err)
		}
		a.readClaimed(claim)
		if got := requests.requests.Load(); got != 0 {
			t.Fatalf("the read of a claim with less than its read's time left sent GitHub %d requests; want none", got)
		}
		if lastError, failures, retry, claimed := state(t, database); lastError != nil || failures != 0 || retry != nil || claimed {
			t.Fatalf("the source holds last_error %v, %d failures, retry %v, claimed %v; want the claim given back with no failure",
				lastError, failures, retry, claimed)
		}
		drainOwed(t, b)
		requireNothingOwed(t, database, "the next claim's read")
	})
	t.Run("a read whose claim ended during the read", func(t *testing.T) {
		t.Parallel()
		a, _, database, branch, _, claim := setup(t)
		branch.holdNextHeadLookupAnswering(http.StatusBadGateway)
		done := make(chan struct{})
		go func() {
			defer close(done)
			a.readClaimed(claim)
		}()
		branch.waitHeld(t)
		lapseClaims(t, database)
		branch.releaseHeld()
		testwait.Receive(t, "the read whose claim ended to return", done)
		if lastError, failures, retry, _ := state(t, database); lastError != nil || failures != 0 || retry != nil {
			t.Fatalf("the read whose claim ended recorded last_error %v, %d failures, retry %v; want nothing", lastError, failures, retry)
		}
		if owed, _, _ := sourceState(t, database); !owed {
			t.Fatal("the source is not owed after a read whose claim ended; want it owed to the next claim")
		}
	})
	t.Run("a failed read's give-back that waits on a row lock past the claim's end", func(t *testing.T) {
		t.Parallel()
		a, _, database, _, _, claim := setup(t)
		ctx := context.Background()
		if _, err := database.Pool.Exec(ctx, `
			update architecture_sources set read_claim_until = clock_timestamp() + interval '3 seconds' where read_claim is not null
		`); err != nil {
			t.Fatalf("end the claim 3 seconds from now: %v", err)
		}
		holder, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the transaction that locks the row: %v", err)
		}
		defer holder.Rollback(ctx)
		if _, err := holder.Exec(ctx, `select 1 from architecture_sources where project_key = 'CORE' for update`); err != nil {
			t.Fatalf("lock the source's row, as a store of another source of the project does, without changing it: %v", err)
		}
		done := make(chan struct{})
		began := time.Now()
		go func() {
			defer close(done)
			a.endClaim(claim)
		}()
		storetest.WaitForLockWaiters(t, holder, 1)
		var live bool
		if err := holder.QueryRow(ctx,
			`select read_claim_until > clock_timestamp() from architecture_sources where project_key = 'CORE'`).Scan(&live); err != nil || !live {
			t.Fatalf("the claim had ended (live %t, err %v) before the give-back queued on the row; the test cannot show a give-back that waited past the end", live, err)
		}
		testwait.Eventually(t, "the claim to end by the database's clock while the give-back waits on the row", func() bool {
			var ended bool
			err := database.Pool.QueryRow(ctx,
				`select read_claim_until <= clock_timestamp() from architecture_sources where project_key = 'CORE'`).Scan(&ended)
			return err == nil && ended
		})
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("let the row go: %v", err)
		}
		testwait.Receive(t, "the give-back to return", done)
		if took := time.Since(began); took >= releaseTimeout {
			t.Fatalf("the give-back returned %s after it began, at or past its %s timeout; it may have given up on the row lock with an error and written nothing, so the row cannot show what a give-back writes once the claim has ended", took, releaseTimeout)
		}
		if lastError, failures, retry, claimed := state(t, database); lastError != nil || failures != 0 || retry != nil || !claimed {
			t.Fatalf("after the give-back that waited past the claim's end the source holds last_error %v, %d failures, retry %v, claimed %v; want the ended claim left as it was, with no failure and no retry time",
				lastError, failures, retry, claimed)
		}
	})
}

// A mark that reaches several sources of a project locks their rows in the order of project_key and
// id, the order in which a store's lockProjectSources locks a project's rows. The test holds the lower
// row as a store does, starts the mark, then takes the higher row as the store goes on: the mark
// waits on the lower row without holding the higher one, so both commit. The higher row is stored
// ahead of the lower one in the table, so a mark that locked the rows in the order it scans them
// would hold the higher row, and the two would deadlock.
func TestAMarkOfManySourcesAndAStoreLockTheirRowsInOneOrder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		mark   func(ctx context.Context, importer *Importer) error
		column string
	}{
		{"a grant", func(ctx context.Context, importer *Importer) error {
			return pgx.BeginFunc(ctx, importer.store.Pool, func(tx pgx.Tx) error {
				return importer.MarkGranted(ctx, tx, 11, "", nil)
			})
		}, "grant_owed_at"},
		{"the hourly mark", func(ctx context.Context, importer *Importer) error {
			importer.markStale(ctx)
			return nil
		}, "read_owed_at"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			importer, database := newImporterFixture(t, &fakeSource{t: t, files: validFiles()})
			var lower, higher int64
			if err := database.Pool.QueryRow(ctx, `
				insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
				values ('CORE', 'legion/ops', 'main', 11, '{"kind":"user","id":"alice"}') returning id
			`).Scan(&higher); err != nil {
				t.Fatalf("add a second source: %v", err)
			}
			if err := database.Pool.QueryRow(ctx, `
				update architecture_sources set read_owed_at = null, answered_at = null
				where project_key = 'CORE' and repo = $1 returning id
			`, archRepo).Scan(&lower); err != nil {
				t.Fatalf("store the first source after the second: %v", err)
			}
			if lower >= higher {
				t.Fatalf("the first source has id %d, the second %d; want the first lower", lower, higher)
			}
			store, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the store: %v", err)
			}
			defer store.Rollback(ctx)
			lock := `select 1 from architecture_sources where project_key = 'CORE' and id = $1 for update`
			if _, err := store.Exec(ctx, lock, lower); err != nil {
				t.Fatalf("the store's lock of the lower row: %v", err)
			}
			marked := make(chan error, 1)
			go func() { marked <- row.mark(ctx, importer) }()
			testwait.Eventually(t, "the mark to wait on the row the store holds", func() bool {
				var waiting bool
				err := database.Pool.QueryRow(ctx, `
					select exists (select 1 from pg_locks l join pg_stat_activity a on a.pid = l.pid
					               where not l.granted and a.datname = current_database())
				`).Scan(&waiting)
				return err == nil && waiting
			})
			if _, err := store.Exec(ctx, lock, higher); err != nil {
				t.Fatalf("the store's lock of the higher row: %v", err)
			}
			if err := store.Commit(ctx); err != nil {
				t.Fatalf("commit the store: %v", err)
			}
			if err := testwait.Receive(t, "the mark to end", marked); err != nil {
				t.Fatalf("the mark answered %v; want both sources marked", err)
			}
			var owed int
			if err := database.Pool.QueryRow(ctx,
				`select count(*) from architecture_sources where project_key = 'CORE' and `+row.column+` is not null`).Scan(&owed); err != nil {
				t.Fatalf("count the owed sources: %v", err)
			}
			if owed != 2 {
				t.Fatalf("the mark left %d sources owed a read; want 2", owed)
			}
		})
	}
}

func TestARefreshBeforeAPushReadsItsHeadSharesTheRead(t *testing.T) {
	t.Parallel()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{
		commitOne: validFiles(), commitTwo: infraFiles(),
	})
	first, second, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var letGo sync.Once
	finish := func() { letGo.Do(func() { close(release) }) }
	defer finish()
	var metadata atomic.Int64
	next := branch.handler()
	head := &headCounter{next: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/legion/arch" {
			if got := r.Header.Get("Authorization"); got != "Bearer ghs_fake_source" {
				t.Errorf("repository metadata used the wrong credential")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			switch metadata.Add(1) {
			case 1:
				close(first)
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			case 2:
				close(second)
			}
		}
		next.ServeHTTP(w, r)
	})}
	_, _, database := twoProcesses(t, branch)
	importer := NewImporter(database, newGitHubClient(t, head), events.NewBroker())
	t.Cleanup(importer.Close)
	taken := countFlightsTaken(importer)
	if err := importer.Pushed(t.Context(), archRepo, "main", nil); err != nil {
		t.Fatalf("mark a push: %v", err)
	}
	testwait.Receive(t, "the first authenticated metadata GET", first)
	if got := head.heads.Load(); got != 0 {
		t.Fatalf("the push read the ref before the metadata gate: %d", got)
	}
	branch.moveHead(commitTwo)
	before := taken.Load()
	refresh := syncInBackground(importer)
	testwait.Eventually(t, "Refresh to enter its flight", func() bool { return taken.Load() > before })
	testwait.Quiet(t, "a second authenticated metadata GET while the push's first GET is held", second, time.Second,
		"the two real receiver handlers are independent and Refresh must join the push's held read")
	finish()
	answer := waitForSync(t, refresh, "the Refresh")
	waitForPushWorkers(t, importer)
	requireSettledAtTheNewerHead(t, database, answer, commitTwo, infraComponents, []string{"architecture.synced " + commitTwo})
	if reads, refs := metadata.Load(), head.heads.Load(); reads != 1 || refs != 1 {
		t.Errorf("push plus Refresh made %d metadata GETs and %d ref GETs, want one of each", reads, refs)
	}
	requireNothingOwed(t, database, "the shared read")
}

func TestARefreshAfterAPushStartsItsHeadTakesTheClaim(t *testing.T) {
	t.Parallel()
	for _, otherProcess := range []bool{false, true} {
		name := "same process"
		if otherProcess {
			name = "another process"
		}
		t.Run(name, func(t *testing.T) {
			branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
			reader, other, database, heads := countedProcesses(t, branch)
			branch.holdNextHeadLookup()
			if err := reader.Pushed(t.Context(), archRepo, "main", nil); err != nil {
				t.Fatalf("mark a push: %v", err)
			}
			branch.waitHeld(t)
			branch.moveHead(commitTwo)
			refresh := reader
			if otherProcess {
				refresh = other
			}
			answer := waitForSync(t, syncInBackground(refresh), "the Refresh while the push's head lookup is held")
			branch.releaseHeld()
			waitForPushWorkers(t, reader)
			waitForPushWorkers(t, other)
			requireSettledAtTheNewerHead(t, database, answer, commitTwo, infraComponents, []string{"architecture.synced " + commitTwo})
			if got := heads.heads.Load(); got != 2 {
				t.Errorf("ref GETs = %d, want one per claim", got)
			}
			requireNothingOwed(t, database, "the Refresh that took the push's claim")
		})
	}
}

func TestAnOldPushMarkSurvivesAnOverlappingNewRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	reader, _, database, heads := countedProcesses(t, branch)
	startReads(t, reader)
	if got := lastCommitOf(t, database, archRepo); got != commitOne {
		t.Fatalf("initial read stored %q, want %q", got, commitOne)
	}
	storedOld, release := make(chan struct{}), make(chan struct{})
	var letGo sync.Once
	finish := func() { letGo.Do(func() { close(release) }) }
	defer finish()
	var finished atomic.Int64
	reader.afterRead = func(_ *readClaim, _ error) {
		if finished.Add(1) == 1 {
			close(storedOld)
			<-release
		}
	}
	branch.holdNextHeadLookup()
	if err := reader.Pushed(ctx, archRepo, "main", nil); err != nil {
		t.Fatalf("mark the push whose read will be held: %v", err)
	}
	branch.waitHeld(t)
	branch.moveHead(commitTwo)
	var project, repo string
	if err := database.Pool.QueryRow(ctx, `
		update architecture_sources set succeeded_at = null
		where enabled and lower(repo) = lower($1) and branch = $2
		returning project_key, repo
	`, archRepo, "main").Scan(&project, &repo); err != nil || project != "CORE" || repo != archRepo {
		t.Fatalf("old push mark returned %q/%q, %v; want CORE/%s", project, repo, err, archRepo)
	}
	branch.releaseHeld()
	testwait.Receive(t, "the first worker read to finish writing before the follow-up", storedOld)
	var owed, legacyDue bool
	if err := database.Pool.QueryRow(ctx, `select read_owed_at is not null, succeeded_at is null
		from architecture_sources where project_key = 'CORE' and repo = $1`, archRepo).Scan(&owed, &legacyDue); err != nil {
		t.Fatal(err)
	}
	if !owed || !legacyDue {
		t.Errorf("the old-head read erased the committed old push: new debt=%t, legacy due marker=%t", owed, legacyDue)
	}
	finish()
	waitForPushWorkers(t, reader)
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Errorf("the follow-up stored %q, want %q without new events or timer marks", got, commitTwo)
	}
	if got := heads.heads.Load(); got != 3 {
		t.Errorf("total head reads = %d, want initial, held, and follow-up", got)
	}
	requireNothingOwed(t, database, "the follow-up for the old push")
}
