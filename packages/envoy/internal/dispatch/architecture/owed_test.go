package architecture

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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

// allRequests counts every request a process sends GitHub, and in charged each one the installation
// token authenticates.
type allRequests struct {
	next     http.Handler
	requests atomic.Int64
	charged  atomic.Int64
}

func (c *allRequests) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.requests.Add(1)
	if r.Header.Get("Authorization") == "Bearer ghs_fake_source" {
		c.charged.Add(1)
	}
	c.next.ServeHTTP(w, r)
}

type receipts struct{ charged, total int64 }

func (c *allRequests) receipts() receipts {
	return receipts{charged: c.charged.Load(), total: c.requests.Load()}
}

func (r receipts) since(before receipts) receipts {
	return receipts{charged: r.charged - before.charged, total: r.total - before.total}
}

// countedRequests installs on importer a GitHub client whose requests reach fake through an
// allRequests.
func countedRequests(t *testing.T, importer *Importer, fake http.Handler) *allRequests {
	t.Helper()
	requests := &allRequests{next: fake}
	importer.github = newGitHubClient(t, requests)
	return requests
}

// countedProcesses is twoProcesses with a count of the head lookups both processes send.
func countedProcesses(t *testing.T, branch *movingBranch) (a, b *Importer, database *store.Store, heads *headCounter) {
	t.Helper()
	heads = &headCounter{next: branch.handler()}
	a, b, database = twoProcessesSending(t, heads)
	return a, b, database, heads
}

// twoProcessesSending is twoProcesses whose GitHub requests both reach handler.
func twoProcessesSending(t *testing.T, handler http.Handler) (a, b *Importer, database *store.Store) {
	t.Helper()
	client := newGitHubClient(t, handler)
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
	return a, b, database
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

// secondsAway shows a retry time read as seconds from now (sourceState), or none.
func secondsAway(seconds *float64) string {
	if seconds == nil {
		return "none"
	}
	return strconv.FormatFloat(*seconds, 'f', 1, 64) + " s"
}

// An end of the App's access whose write fails is not applied: its transaction, which also claims
// the delivery, rolls back, the intake hands the delivery back, and the redelivery applies it. The
// end only invalidates the stored authority, so neither receipt asks GitHub anything, and the
// source's next read records GitHub's refusal.
func TestAnEndOfAccessWhoseWriteFailsIsAppliedAgainAndAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	if answer := syncCore(ctx, importer); answer.err != nil {
		t.Fatalf("import the source: %+v", answer)
	}
	if _, err := database.Pool.Exec(ctx, `
		create sequence refused_writes;
		create function refuse_the_first_write() returns trigger language plpgsql as $$
		begin
			if nextval('refused_writes') = 1 then
				raise exception 'the test refuses the first write';
			end if;
			return new;
		end $$;
		create trigger refuse_the_first_write before insert on events
			for each row when (new.type = 'github_repository.invalidated') execute function refuse_the_first_write();
	`); err != nil {
		t.Fatalf("make the database refuse the end's first write: %v", err)
	}
	fake.installationStatus = http.StatusNotFound
	pushes := startPushBus(t, importer, database)
	installation := map[string]any{"id": float64(11), "account": map[string]any{"login": "legion"}}
	arch := map[string]any{"id": float64(7), "name": "arch", "full_name": archRepo, "private": true,
		"owner": map[string]any{"login": "legion"}}
	before := countsOf(fake)
	pushes.publishGitHub(t, "installation", "end-refused-once", "end-refused-once-1",
		map[string]any{"action": "deleted", "installation": installation, "repositories": []any{arch}})
	pushes.awaitHandedOver(t)
	waitForPushWorkers(t, importer)
	var attempts, invalidations int64
	if err := database.Pool.QueryRow(ctx, `
		select (select last_value from refused_writes), (select count(*) from events where type = 'github_repository.invalidated')
	`).Scan(&attempts, &invalidations); err != nil {
		t.Fatalf("read the end's writes: %v", err)
	}
	if attempts != 2 || invalidations != 1 {
		t.Fatalf("the end of access was written %d times and stored %d invalidations; want 2 and 1: the refused write and its redelivery", attempts, invalidations)
	}
	if made := countsOf(fake).since(before); made != (gitHubCounts{}) {
		t.Fatalf("the end of access and its redelivery made %+v GitHub calls; want none", made)
	}
	requireNothingOwed(t, database, "the end of access and its redelivery")
	if answer := syncCore(ctx, importer); answer.err == nil {
		t.Fatalf("the next read after the end of access answered %+v; want GitHub's refusal", answer)
	}
	if recorded := recordedImport(t, database); !strings.Contains(recorded, " failed: ") {
		t.Fatalf("after the next read the source records %s; want GitHub's refusal of its read", recorded)
	}
}

// One grant delivery the intake receives twice marks its sources once: the grant's mark commits
// with the claim of its delivery. The source's last read GitHub refused the App 5 minutes before,
// so the mark makes one read due, which finds the access restored; the second receipt marks nothing
// and reads nothing.
func TestAGrantDeliveryReceivedTwiceReadsItsSourcesOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), installationStatus: http.StatusNotFound}
	importer, database := newImporterFixture(t, fake)
	if answer := syncCore(ctx, importer); answer.err == nil {
		t.Fatalf("the sync of a repository the App is not installed on answered %+v; want its failure", answer)
	}
	fake.installationStatus = 0
	ageSync(t, database, "5 minutes")
	pushes := startPushBus(t, importer, database)
	body := map[string]any{"action": "created", "installation": map[string]any{"id": float64(11), "account": map[string]any{"login": "legion"}},
		"repositories": []any{map[string]any{"id": float64(7), "name": "arch", "full_name": archRepo}}}
	before := countsOf(fake)
	pushes.publishGitHub(t, "installation", "grant-once", "grant-once-1", body)
	pushes.awaitHandedOver(t)
	drainOwed(t, importer)
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("the grant made %+v GitHub calls; want 1 head lookup", made)
	}
	if got := lastCommitOf(t, database, archRepo); got != commitOne || grantMarked(t, database, archRepo) {
		t.Fatalf("after the grant the source holds %s with a grant mark %t; want %s and no mark", got, grantMarked(t, database, archRepo), commitOne)
	}
	pushes.publishGitHub(t, "installation", "grant-once", "grant-once-2", body)
	pushes.awaitHandedOver(t)
	drainOwed(t, importer)
	if grantMarked(t, database, archRepo) {
		t.Fatal("the grant's delivery received again left a grant mark; want none: its first receipt claimed the delivery")
	}
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("the grant's delivery received twice made %+v GitHub calls; want 1 head lookup, the first receipt's", made)
	}
}

// An acceptance of new permissions (installation new_permissions_accepted) is a grant on its
// installation: a source whose last read GitHub refused for want of Contents: read is due 5
// minutes after that answer, and its read finds the permission granted, as the release before's
// next pass does.
func TestAnAcceptanceOfNewPermissionsReadsASourceRefusedForAPermission(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles(), contents: "none"}
	importer, database := newImporterFixture(t, fake)
	if answer := syncCore(ctx, importer); answer.err == nil {
		t.Fatalf("the sync of a repository the App may not read answered %+v; want its refusal", answer)
	}
	var kind string
	if err := database.Pool.QueryRow(ctx, `select coalesce(failed_tree_kind, '-') from architecture_sources where project_key = 'CORE'`).Scan(&kind); err != nil || kind != failedAuthority {
		t.Fatalf("the refusal is recorded as %q (err %v); want %q, a refusal of the App's access", kind, err, failedAuthority)
	}
	fake.contents = ""
	ageSync(t, database, "5 minutes")
	pushes := startPushBus(t, importer, database)
	before := countsOf(fake)
	pushes.publishGitHub(t, "installation", "permissions-accepted", "permissions-accepted-1", map[string]any{
		"action": "new_permissions_accepted", "installation": map[string]any{"id": float64(11), "account": map[string]any{"login": "legion"}},
	})
	pushes.awaitHandedOver(t)
	drainOwed(t, importer)
	made := countsOf(fake).since(before)
	t.Logf("P1_RECEIVES permissions_accepted installations=%d heads=%d trees=%d blobs=%d", made.installations, made.heads, made.trees, made.blobs)
	if made.heads != 1 {
		t.Fatalf("the acceptance of new permissions made %+v GitHub calls; want the read it made due, 1 head lookup", made)
	}
	if got := lastCommitOf(t, database, archRepo); got != commitOne || grantMarked(t, database, archRepo) {
		t.Fatalf("after the acceptance the source holds %s with a grant mark %t; want %s and no mark", got, grantMarked(t, database, archRepo), commitOne)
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

// A read GitHub does not answer leaves its source owed and waits: 15 minutes after the first such
// read and 30 after the second, by the database's clock; no wake reads the source before then.
// Once GitHub answers, the read clears the owed read and the backoff.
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
			t.Fatalf("after %s the source is owed %t with %d failed reads and its retry %s away; want owed, %d, and about %v",
				what, owed, got, secondsAway(retry), failures, wait)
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
	requireBackoff("the first read GitHub failed", 1, 15*time.Minute)
	drainOwed(t, importer)
	requireBackoff("the second read GitHub failed", 2, 30*time.Minute)

	fake.treeStatus = 0
	drainOwed(t, importer)
	if recorded := recordedImport(t, database); recorded != commitOne {
		t.Fatalf("after GitHub answered the source records %s; want an import of %s", recorded, commitOne)
	}
	owed, failures, retry := sourceState(t, database)
	if owed || failures != 0 || retry != nil {
		t.Fatalf("after the read GitHub answered the source is owed %t with %d failed reads and retry %s; want none of them", owed, failures, secondsAway(retry))
	}
}

// A push ends a backoff: the source is due at the push, as the release before reads a push at once,
// and the backoff keeps its count of failed reads, so a push's read GitHub fails too waits 30
// minutes, and one GitHub answers clears the count.
func TestAPushDuringABackoffReadsAtThePush(t *testing.T) {
	t.Parallel()
	fake := &fakeSource{t: t, files: validFiles(), treeStatus: http.StatusBadGateway}
	importer, database := newImporterFixture(t, fake)
	pushImport(t, importer)
	if _, failures, retry := sourceState(t, database); failures != 1 || retry == nil || *retry < 60 {
		t.Fatalf("after a read GitHub failed the source has %d failed reads and its retry %s away; want 1 and a retry minutes away",
			failures, secondsAway(retry))
	}

	before := countsOf(fake)
	pushImport(t, importer)
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("a push during the backoff made %+v GitHub calls; want its read, 1 head lookup", made)
	}
	owed, failures, retry := sourceState(t, database)
	if !owed || failures != 2 || retry == nil || *retry < (30*time.Minute-10*time.Second).Seconds() || *retry > (30*time.Minute).Seconds()+1 {
		t.Fatalf("after the push's read GitHub failed the source is owed %t with %d failed reads and its retry %s away; want owed, 2, and about 30m0s",
			owed, failures, secondsAway(retry))
	}

	fake.treeStatus = 0
	pushImport(t, importer)
	if recorded := recordedImport(t, database); recorded != commitOne {
		t.Fatalf("after a push GitHub answered the source records %s; want an import of %s", recorded, commitOne)
	}
	if owed, failures, retry := sourceState(t, database); owed || failures != 0 || retry != nil {
		t.Fatalf("after the push's read GitHub answered the source is owed %t with %d failed reads and retry %s; want none of them",
			owed, failures, secondsAway(retry))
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
	if !owed || failures != 1 || retry == nil || *retry < (15*time.Minute-10*time.Second).Seconds() || *retry > (15*time.Minute).Seconds()+1 {
		t.Fatalf("after the read the source is owed %t with %d failed reads and its retry %s away; want owed, 1, and about 15m0s", owed, failures, secondsAway(retry))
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

// A save in Settings through the release before, during a push's read, keeps that read's claim and
// fences it, so it stores nothing, and owes one follow-up read; that read waits until 5 minutes
// after the save, and stores the head after the save.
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
	if got := heads.heads.Load(); got != 2 {
		t.Errorf("before 5 minutes after the answer at A there were %d head reads in total, want two", got)
	}
	reachTheSaveHold(t, database)
	drainOwed(t, reader)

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

// Saves in Settings a minute apart share one read, 5 minutes after the first: the second save keeps
// the time the first set. The release before reads both at its next pass, or twice if one of its
// passes falls between them.
func TestSavesInSettingsAMinuteApartShareOneReadFiveMinutesAfterTheFirst(t *testing.T) {
	t.Parallel()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	heads := &headCounter{next: branch.handler()}
	requests := &allRequests{next: heads}
	reader, _, database := twoProcessesSending(t, requests)
	startReads(t, reader)
	if got := lastCommitOf(t, database, archRepo); got != commitOne {
		t.Fatalf("the first import stored %q, want %q", got, commitOne)
	}

	branch.moveHead(commitTwo)
	before := requests.receipts()
	saveArchitectureSourceAsOldReplica(t, database)
	drainOwed(t, reader)
	requireTheSaveHold(t, database, 5*time.Minute)
	aMinutePasses(t, database)
	saveArchitectureSourceAsOldReplica(t, database)
	drainOwed(t, reader)
	if got := heads.heads.Load(); got != 1 {
		t.Fatalf("two saves a minute apart made %d head reads in all before 5 minutes after the first; want 1, the import", got)
	}
	requireTheSaveHold(t, database, 4*time.Minute)
	reachTheSaveHold(t, database)
	drainOwed(t, reader)
	sent := requests.receipts().since(before)
	t.Logf("P1_RECEIVES saves_a_minute_apart heads=%d charged=%d total=%d", heads.heads.Load()-1, sent.charged, sent.total)
	if got := heads.heads.Load(); got != 2 {
		t.Errorf("two saves a minute apart made %d head reads in all; want 2, the import and one read", got)
	}
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Errorf("the read the saves share stored %q, want %q", got, commitTwo)
	}
	requireNothingOwed(t, database, "the read the saves share")
}

// A save in Settings of a source owed no read, here one GitHub last answered 6 minutes before, is
// read 5 minutes after the save; the release before reads it at its next pass.
func TestASaveInSettingsOfAnIdleSourceIsReadFiveMinutesAfterIt(t *testing.T) {
	t.Parallel()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	heads := &headCounter{next: branch.handler()}
	requests := &allRequests{next: heads}
	reader, _, database := twoProcessesSending(t, requests)
	startReads(t, reader)
	ageSync(t, database, "6 minutes")
	branch.moveHead(commitTwo)
	before := requests.receipts()
	saveArchitectureSourceAsOldReplica(t, database)
	drainOwed(t, reader)
	if got := heads.heads.Load(); got != 1 {
		t.Fatalf("a save made %d head reads in all before 5 minutes after it; want 1, the import", got)
	}
	requireTheSaveHold(t, database, 5*time.Minute)
	reachTheSaveHold(t, database)
	drainOwed(t, reader)
	sent := requests.receipts().since(before)
	t.Logf("P1_RECEIVES save_of_idle_source heads=%d charged=%d total=%d", heads.heads.Load()-1, sent.charged, sent.total)
	if got := heads.heads.Load(); got != 2 {
		t.Errorf("the import and a save 6 minutes after its answer made %d head reads; want 2", got)
	}
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Errorf("the read 5 minutes after the save stored %q, want %q", got, commitTwo)
	}
	requireNothingOwed(t, database, "the read 5 minutes after the save")
}

// Two saves in Settings 6 minutes apart on a source owed no read cost two reads, each 5 minutes
// after its save, and no more through 30 minutes after the first save: the first read served the
// first save, so the second save holds a read of its own. This is a named limit of the rule: the
// release before reads both saves once when its next pass comes more than 6 minutes after the
// first, as it reads any two saves with no pass between them once.
func TestSavesInSettingsSixMinutesApartCostTwoReadsAndNoMore(t *testing.T) {
	t.Parallel()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	heads := &headCounter{next: branch.handler()}
	requests := &allRequests{next: heads}
	reader, _, database := twoProcessesSending(t, requests)
	startReads(t, reader)
	ageSync(t, database, "6 minutes")
	branch.moveHead(commitTwo)
	before := requests.receipts()
	saveArchitectureSourceAsOldReplica(t, database)
	drainOwed(t, reader)
	requireTheSaveHold(t, database, 5*time.Minute)
	reachTheSaveHold(t, database)
	drainOwed(t, reader)
	if got := heads.heads.Load() - 1; got != 1 {
		t.Fatalf("the first save made %d head reads by 5 minutes after it; want 1", got)
	}
	ageSync(t, database, "1 minute")
	saveArchitectureSourceAsOldReplica(t, database)
	drainOwed(t, reader)
	if got := heads.heads.Load() - 1; got != 1 {
		t.Fatalf("the saves made %d head reads before 5 minutes after the second; want 1", got)
	}
	requireTheSaveHold(t, database, 5*time.Minute)
	reachTheSaveHold(t, database)
	drainOwed(t, reader)
	// Minutes 12 to 30 after the first save: each minute's claim and the hourly mark find nothing
	// owed, so they start no read.
	for range 19 {
		ageSync(t, database, "1 minute")
		reader.markStale(t.Context())
		drainOwed(t, reader)
	}
	reads, sent := heads.heads.Load()-1, requests.receipts().since(before)
	t.Logf("P1_RECEIVES saves_six_minutes_apart heads=%d charged=%d total=%d", reads, sent.charged, sent.total)
	if reads != 2 {
		t.Errorf("two saves 6 minutes apart made %d head reads through 30 minutes after the first; want exactly 2, one per save", reads)
	}
	if got := lastCommitOf(t, database, archRepo); got != commitTwo {
		t.Errorf("the second save's read stored %q, want %q", got, commitTwo)
	}
	requireNothingOwed(t, database, "the second save's read")
}

// A save in Settings while a read GitHub did not answer waits out its backoff makes the source due
// within 5 minutes, as the release before reads it at its next pass; the backoff keeps its count of
// failed reads.
func TestASaveInSettingsDuringABackoffReadsWithinFiveMinutes(t *testing.T) {
	t.Parallel()
	fake := &fakeSource{t: t, files: validFiles(), treeStatus: http.StatusBadGateway}
	importer, database := newImporterFixture(t, fake)
	pushImport(t, importer)
	if _, failures, retry := sourceState(t, database); failures != 1 || retry == nil || *retry < (14*time.Minute).Seconds() {
		t.Fatalf("after a read GitHub failed the source has %d failed reads and its retry %s away; want 1 and about 15m0s",
			failures, secondsAway(retry))
	}
	saveArchitectureSourceAsOldReplica(t, database)
	owed, failures, retry := sourceState(t, database)
	if !owed || failures != 1 || retry == nil || *retry < (5*time.Minute-10*time.Second).Seconds() || *retry > (5*time.Minute).Seconds()+1 {
		t.Fatalf("after the save the source is owed %t with %d failed reads and its retry %s away; want owed, 1, and about 5m0s",
			owed, failures, secondsAway(retry))
	}
	fake.treeStatus = 0
	before := countsOf(fake)
	drainOwed(t, importer)
	if made := countsOf(fake).since(before); made != (gitHubCounts{}) {
		t.Fatalf("a wake before the save's 5 minutes made %+v GitHub calls; want none", made)
	}
	reachTheSaveHold(t, database)
	drainOwed(t, importer)
	if recorded := recordedImport(t, database); recorded != commitOne {
		t.Fatalf("the read 5 minutes after the save recorded %s; want an import of %s", recorded, commitOne)
	}
	requireNothingOwed(t, database, "the read 5 minutes after the save")
}

// A save in Settings during a push's read fences that read, so it stores nothing, and owes exactly
// one follow-up read, 5 minutes after the save, which a second save a minute later shares; the
// release before's read stores nothing either once a save rewrites the row, and its next pass reads
// the saved source once.
func TestASaveDuringAReadCostsOneFollowUpRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	requests := countedRequests(t, importer, fake.handler())
	if answer := syncCore(ctx, importer); answer.err != nil {
		t.Fatalf("import the source: %+v", answer)
	}
	fake.commit, fake.files, fake.holdArchBlobs = commitTwo, infraFiles(), true
	before, sentBefore := countsOf(fake), requests.receipts()
	if err := importer.Pushed(ctx, archRepo, "main", nil); err != nil {
		t.Fatalf("mark a push: %v", err)
	}
	fake.blobs.waitHeld(t)
	saveArchitectureSourceAsOldReplica(t, database)
	fake.blobs.releaseHeld(t)
	waitForPushWorkers(t, importer)
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("before 5 minutes after the save the push and the save made %+v GitHub calls; want the fenced read alone", made)
	}
	if got := syncedEvents(t, database); got != 1 {
		t.Fatalf("%d architecture.synced events; want 1, the import: the fenced read stores nothing", got)
	}
	requireTheSaveHold(t, database, 5*time.Minute)
	aMinutePasses(t, database)
	saveArchitectureSourceAsOldReplica(t, database)
	drainOwed(t, importer)
	if made := countsOf(fake).since(before); made.heads != 1 {
		t.Fatalf("a second save a minute after the save during the read made %+v GitHub calls in all before 5 minutes after the first; want the fenced read alone", made)
	}
	requireTheSaveHold(t, database, 4*time.Minute)
	reachTheSaveHold(t, database)
	drainOwed(t, importer)
	made, sent := countsOf(fake).since(before), requests.receipts().since(sentBefore)
	t.Logf("P1_RECEIVES save_during_read installations=%d heads=%d trees=%d blobs=%d charged=%d total=%d",
		made.installations, made.heads, made.trees, made.blobs, sent.charged, sent.total)
	if made.heads != 2 {
		t.Errorf("the push, two saves and the follow-up made %d head lookups; want 2, the fenced read and one follow-up", made.heads)
	}
	if recorded := recordedImport(t, database); recorded != commitTwo {
		t.Errorf("after the follow-up the source records %s; want an import of %s", recorded, commitTwo)
	}
	requireNothingOwed(t, database, "the follow-up read")
}

// requireTheSaveHold fails unless CORE's source is owed a read held until about hold from now.
func requireTheSaveHold(t *testing.T, database *store.Store, hold time.Duration) {
	t.Helper()
	owed, _, away := sourceState(t, database)
	if !owed || away == nil || *away < (hold-10*time.Second).Seconds() || *away > hold.Seconds()+1 {
		t.Fatalf("the source is owed %t with its read held %s from now; want owed and about %v", owed, secondsAway(away), hold)
	}
}

// aMinutePasses moves the time a save holds CORE's read until a minute back, as a minute passing does.
func aMinutePasses(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update architecture_sources set read_retry_at = read_retry_at - interval '1 minute'
		where project_key = 'CORE' and read_retry_at is not null
	`); err != nil {
		t.Fatalf("move the time the save holds the read until a minute back: %v", err)
	}
}

// reachTheSaveHold moves the time a save holds CORE's read until to just past.
func reachTheSaveHold(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update architecture_sources set read_retry_at = now() - interval '1 second'
		where project_key = 'CORE' and read_retry_at is not null
	`); err != nil {
		t.Fatalf("reach the time the save holds the read until: %v", err)
	}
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

// A Refresh after a push's read looked the head up answers the head after its call, from any
// process: it waits for that read, which keeps its claim and stores the older head, and then the
// head is read again, as two syncs in one process share one read.
func TestARefreshAfterAPushStartsItsHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		otherProcess bool
	}{
		{"in the same process waits for the push's read and reads the head again", false},
		{"in another process waits for the push's read and reads the head again", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
			reader, other, database, heads := countedProcesses(t, branch)
			refresh := reader
			if row.otherProcess {
				refresh = other
			}
			taken := countFlightsTaken(refresh)
			branch.holdNextHeadLookup()
			if err := reader.Pushed(t.Context(), archRepo, "main", nil); err != nil {
				t.Fatalf("mark a push: %v", err)
			}
			branch.waitHeld(t)
			branch.moveHead(commitTwo)
			held := claimAndMarksOf(t, database)
			answered := syncInBackground(refresh)
			if row.otherProcess {
				awaitTheMarkBesideTheClaim(t, database, held, "the Refresh in another process")
			} else {
				testwait.Eventually(t, "the Refresh to wait for the push's read", func() bool { return taken.Load() > 0 })
			}
			branch.releaseHeld()
			answer := waitForSync(t, answered, "the Refresh")
			waitForPushWorkers(t, reader)
			waitForPushWorkers(t, other)
			requireSettledAtTheNewerHead(t, database, answer, commitTwo, infraComponents,
				[]string{"architecture.synced " + commitOne, "architecture.synced " + commitTwo})
			if got := heads.heads.Load(); got != 2 {
				t.Errorf("ref GETs = %d, want one per claim", got)
			}
			requireNothingOwed(t, database, "the Refresh")
		})
	}
}

// heldClaim is the claim token of CORE's source and its count of marks.
type heldClaim struct {
	claim string
	marks int64
}

func claimAndMarksOf(t *testing.T, database *store.Store) heldClaim {
	t.Helper()
	var held heldClaim
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(read_claim, ''), read_marks from architecture_sources where project_key = 'CORE' and repo = $1
	`, archRepo).Scan(&held.claim, &held.marks); err != nil {
		t.Fatalf("read CORE's claim and marks: %v", err)
	}
	return held
}

// awaitTheMarkBesideTheClaim waits for a person's sync to write its mark on CORE's source, and
// fails if the sync took the claim of the read that held it: a person's sync takes no claim from a
// read that may still ask GitHub, as the read held here at GitHub may.
func awaitTheMarkBesideTheClaim(t *testing.T, database *store.Store, held heldClaim, who string) {
	t.Helper()
	var now heldClaim
	testwait.Eventually(t, who+" to write its mark", func() bool {
		now = claimAndMarksOf(t, database)
		return now.marks > held.marks
	})
	if now.claim != held.claim {
		t.Fatalf("%s took the claim %q of the read that held the source as %q; want it to leave the claim and wait for that read",
			who, now.claim, held.claim)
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

// Two pushes recorded before a read looks the branch head up are both answered by that lookup: the
// read counts its marks just before the lookup, so the second push leaves nothing owed. The two
// pushes cost GitHub what one push costs.
func TestTwoPushesBeforeAReadsHeadLookupCostOneRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	requests := countedRequests(t, importer, fake.handler())
	if answer := syncCore(ctx, importer); answer.err != nil {
		t.Fatalf("import the source: %+v", answer)
	}
	before := requests.receipts()
	pushImport(t, importer)
	one := requests.receipts().since(before)

	fake.holdInstallations = true
	before = requests.receipts()
	if err := importer.Pushed(ctx, archRepo, "main", nil); err != nil {
		t.Fatalf("the first push answered %v; want nil", err)
	}
	fake.installations.waitHeld(t)
	if err := importer.Pushed(ctx, archRepo, "main", nil); err != nil {
		t.Fatalf("the second push answered %v; want nil", err)
	}
	fake.installations.releaseHeld(t)
	waitForPushWorkers(t, importer)
	two := requests.receipts().since(before)
	t.Logf("P1_RECEIVES two_pushes_before_head charged=%d total=%d one_push_charged=%d one_push_total=%d", two.charged, two.total, one.charged, one.total)
	if one.total == 0 || two != one {
		t.Fatalf("two pushes before the read's head lookup cost %+v; want %+v, what one push's read costs", two, one)
	}
	requireNothingOwed(t, database, "the read that looked the head up after both pushes")
}

// A Refresh in the process whose push read looked the head up, while that read downloads the notes
// of the new commit, waits for the read and then reads the head again: the push's read alone
// downloads the trees and the blobs, and the Refresh answers what it stored.
func TestARefreshAfterAPushReadsItsHeadDownloadsTheNewNotesOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	var watch atomic.Bool
	again := make(chan struct{})
	var seen sync.Once
	upstream := fake.handler()
	requests := countedRequests(t, importer, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if watch.Load() && strings.Contains(r.URL.Path, "/git/trees/") {
			seen.Do(func() { close(again) })
		}
		upstream.ServeHTTP(w, r)
	}))
	if answer := syncCore(ctx, importer); answer.err != nil {
		t.Fatalf("import the source: %+v", answer)
	}
	fake.commit, fake.files, fake.holdArchBlobs = commitTwo, infraFiles(), true
	taken := countFlightsTaken(importer)
	before, beforeReceipts := countsOf(fake), requests.receipts()
	if err := importer.Pushed(ctx, archRepo, "main", nil); err != nil {
		t.Fatalf("mark a push: %v", err)
	}
	fake.blobs.waitHeld(t)
	watch.Store(true)
	refresh := syncInBackground(importer)
	testwait.Eventually(t, "the Refresh to take a flight", func() bool { return taken.Load() > 0 })
	testwait.Quiet(t, "a tree read beside the push's read held at its blobs", again, time.Second,
		"the fake's handlers run independently, so a Refresh that read the notes itself would read a tree here")
	fake.blobs.releaseHeld(t)
	answer := waitForSync(t, refresh, "the Refresh")
	waitForPushWorkers(t, importer)
	made, sent := countsOf(fake).since(before), requests.receipts().since(beforeReceipts)
	t.Logf("P1_RECEIVES refresh_after_head installations=%d heads=%d trees=%d blobs=%d charged=%d total=%d",
		made.installations, made.heads, made.trees, made.blobs, sent.charged, sent.total)
	if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitTwo {
		t.Fatalf("the Refresh answered %+v (err %v); want the row at %s", answer.source, answer.err, commitTwo)
	}
	if made.trees != 2 || made.blobs != len(infraFiles()) {
		t.Fatalf("a push and a Refresh after its head lookup read %d trees and %d blobs; want 2 and %d, the push's read alone",
			made.trees, made.blobs, len(infraFiles()))
	}
	if got := syncedEvents(t, database); got != 2 {
		t.Fatalf("%d architecture.synced events; want 2, the import and the push's read", got)
	}
	requireNothingOwed(t, database, "the push's read and the Refresh")
}

// gitHubPaths counts the head lookups, tree reads and blob reads that reach next.
type gitHubPaths struct {
	next                http.Handler
	heads, trees, blobs atomic.Int64
}

func (c *gitHubPaths) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.Contains(r.URL.Path, "/commits/"):
		c.heads.Add(1)
	case strings.Contains(r.URL.Path, "/git/trees/"):
		c.trees.Add(1)
	case strings.Contains(r.URL.Path, "/git/blobs/"):
		c.blobs.Add(1)
	}
	c.next.ServeHTTP(w, r)
}

// A push's read held at the blobs of a new commit keeps its claim against a Refresh from any
// process: a Refresh from another process, and then one from the push's process, both wait for
// it, it stores the new commit, and the head is looked up again after it. The notes of the new
// commit download once.
func TestARefreshFromEachProcessDuringAPushReadDownloadsTheNotesOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	paths := &gitHubPaths{next: branch.handler()}
	requests := &allRequests{next: paths}
	pusher, other, database := twoProcessesSending(t, requests)
	if _, err := pusher.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("import %s: %v", commitOne, err)
	}
	waitForPushWorkers(t, pusher)
	taken := countFlightsTaken(pusher)
	branch.moveHead(commitTwo)
	branch.holdBlobs(commitTwo)
	heads0, trees0, blobs0, before := paths.heads.Load(), paths.trees.Load(), paths.blobs.Load(), requests.receipts()
	if err := pusher.Pushed(ctx, archRepo, "main", nil); err != nil {
		t.Fatalf("mark a push: %v", err)
	}
	branch.waitHeld(t)
	held := claimAndMarksOf(t, database)
	fromOther := syncInBackground(other)
	var tookTheClaim bool
	testwait.Eventually(t, "the Refresh in the other process to write its mark", func() bool {
		now := claimAndMarksOf(t, database)
		tookTheClaim = now.claim != held.claim
		return now.marks > held.marks
	})
	joined := taken.Load()
	fromPusher := syncInBackground(pusher)
	testwait.Eventually(t, "the Refresh in the push's process to wait for its read", func() bool { return taken.Load() > joined })
	branch.releaseHeld()
	answers := map[string]syncAnswer{
		"the Refresh in the other process":  waitForSync(t, fromOther, "the Refresh in the other process"),
		"the Refresh in the push's process": waitForSync(t, fromPusher, "the Refresh in the push's process"),
	}
	waitForPushWorkers(t, pusher)
	waitForPushWorkers(t, other)
	heads, trees, blobs := paths.heads.Load()-heads0, paths.trees.Load()-trees0, paths.blobs.Load()-blobs0
	sent := requests.receipts().since(before)
	t.Logf("P1_RECEIVES cross_process_refresh heads=%d trees=%d blobs=%d charged=%d total=%d took_live_claim=%t",
		heads, trees, blobs, sent.charged, sent.total, tookTheClaim)
	if tookTheClaim {
		t.Errorf("the Refresh in the other process took the claim of the push's read held at its blobs; want it to wait for that read")
	}
	for who, answer := range answers {
		if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitTwo {
			t.Errorf("%s answered %+v (err %v); want the row at %s", who, answer.source, answer.err, commitTwo)
		}
	}
	if trees != 2 || blobs != int64(len(infraFiles())) {
		t.Errorf("the push's read and two Refreshes read %d trees and %d blobs; want 2 and %d, the notes of %s once",
			trees, blobs, len(infraFiles()), commitTwo)
	}
	if heads > 3 {
		t.Errorf("the push's read and two Refreshes made %d head lookups; want at most 3, the push's and one for each Refresh", heads)
	}
	requireNothingOwed(t, database, "the push's read and the Refreshes")
}

// A read whose write of the import the database refuses keeps its claim (endRead) and stores the
// parts it got under it (keepReadParts). A Refresh from another process 1 second later waits until
// 2 minutes after that claim, which leaves its call 1 second; the read it then claims runs to its
// own read time, past the call's deadline, and stores the import, with no failure recorded. It asks
// GitHub for the head and takes every tree and blob from the parts the failed read kept, where
// main's Refresh reads the notes again, so the two reads cost less than main's.
func TestARefreshAfterAReadTheDatabaseFailedReadsToItsOwnReadTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	branch := newMovingBranch(t, commitOne, map[string]map[string]string{commitOne: validFiles(), commitTwo: infraFiles()})
	paths := &gitHubPaths{next: branch.handler()}
	requests := &allRequests{next: paths}
	holder, refresher, database := twoProcessesSending(t, requests)
	if _, err := holder.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("import %s: %v", commitOne, err)
	}
	waitForPushWorkers(t, holder)
	branch.moveHead(commitTwo)
	if _, err := database.Pool.Exec(ctx, `
		create function refuse_the_read() returns trigger language plpgsql as $$
		begin
			raise exception 'the test refuses this write of the read';
		end $$;
		create trigger refuse_the_read before insert on components for each row execute function refuse_the_read();
	`); err != nil {
		t.Fatalf("make the database refuse the import: %v", err)
	}
	type spent struct {
		heads, trees, blobs int64
		sent                receipts
	}
	spentSince := func(heads, trees, blobs int64, before receipts) spent {
		return spent{paths.heads.Load() - heads, paths.trees.Load() - trees, paths.blobs.Load() - blobs, requests.receipts().since(before)}
	}
	heads0, trees0, blobs0, before := paths.heads.Load(), paths.trees.Load(), paths.blobs.Load(), requests.receipts()
	if _, _, err := holder.markDue(ctx, archRepo, "main", nil); err != nil {
		t.Fatalf("mark the source as a push does: %v", err)
	}
	claim, err := holder.claimOwed(ctx)
	if err != nil || claim == nil {
		t.Fatalf("claim the source: %v, %v; want a claim", claim, err)
	}
	var readErr error
	holder.afterRead = func(_ *readClaim, err error) { readErr = err }
	holder.readClaimed(claim)
	holder.afterRead = nil
	if readErr == nil || !strings.Contains(readErr.Error(), "the test refuses this write of the read") {
		t.Fatalf("the read answered %v; want the database's refusal of the import", readErr)
	}
	held := spentSince(heads0, trees0, blobs0, before)
	if _, err := database.Pool.Exec(ctx, `drop function refuse_the_read() cascade`); err != nil {
		t.Fatalf("let the database take the import again: %v", err)
	}

	kept := claimAndMarksOf(t, database)
	start := time.Now()
	deadlines := clocktest.New(start)
	refresher.Clock = deadlines
	heads1, trees1, blobs1, before := paths.heads.Load(), paths.trees.Load(), paths.blobs.Load(), requests.receipts()
	answered := syncInBackground(refresher)
	awaitTheMarkBesideTheClaim(t, database, kept, "the Refresh in the other process")
	deadlines.AwaitArmedAt(t, "the Refresh's call deadline", start.Add(syncTimeout))
	deadlines.Advance(syncTimeout - time.Second)
	branch.holdNextHeadLookup()
	// The kept claim's read time passes: 2 minutes after the claim, 3 minutes before its end.
	if _, err := database.Pool.Exec(ctx, `
		update architecture_sources set read_claim_until = now() + interval '3 minutes' - interval '1 second'
		where read_claim = $1
	`, kept.claim); err != nil {
		t.Fatalf("pass the kept claim's read time: %v", err)
	}
	branch.waitHeld(t)
	deadlines.Advance(2 * time.Second)
	branch.releaseHeld()
	answer := waitForSync(t, answered, "the Refresh in the other process")
	waitForPushWorkers(t, refresher)
	waitForPushWorkers(t, holder)
	refreshed := spentSince(heads1, trees1, blobs1, before)
	t.Logf("P1_RECEIVES refresh_after_kept_claim holder_heads=%d holder_trees=%d holder_blobs=%d holder_charged=%d holder_total=%d refresh_heads=%d refresh_trees=%d refresh_blobs=%d refresh_charged=%d refresh_total=%d answer_err=%v",
		held.heads, held.trees, held.blobs, held.sent.charged, held.sent.total,
		refreshed.heads, refreshed.trees, refreshed.blobs, refreshed.sent.charged, refreshed.sent.total, answer.err)
	if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitTwo {
		t.Errorf("the Refresh answered %+v (err %v); want the row at %s", answer.source, answer.err, commitTwo)
	}
	if row := claimedRowOf(t, database); row.failures != 0 || row.lastError != "-" || row.retry != "-" || row.lastCommit != commitTwo {
		t.Errorf("after the Refresh the source holds %+v; want %s, no failure and no retry time", row, commitTwo)
	}
	if held.heads != 1 || refreshed.heads != 1 || refreshed.trees != 0 || refreshed.blobs != 0 || held.trees == 0 || held.blobs == 0 {
		t.Errorf("the failed read sent %+v and the Refresh %+v; want one head lookup each, the notes of %s read by the failed read, and no tree or blob asked for again by the Refresh", held, refreshed, commitTwo)
	}
	requireNothingOwed(t, database, "the Refresh after the read the database failed")
}

// keepClaim forgets the kept claims that ended, so a process whose reads fail on the database and
// that no person's sync reaches does not keep every claim it ever kept.
func TestKeepClaimForgetsTheKeptClaimsThatEnded(t *testing.T) {
	t.Parallel()
	importer := &Importer{kept: map[string]time.Time{"ended": time.Now().Add(-time.Second)}}
	importer.keepClaim(&readClaim{token: "live"})
	if _, ok := importer.kept["ended"]; ok || len(importer.kept) != 1 {
		t.Fatalf("after keepClaim the kept claims are %v; want only the claim it kept", importer.kept)
	}
}

// A Refresh whose mark a read in another process answers with a refusal answers with that refusal,
// as a Refresh that reads the source itself does: after that read finds the branch deleted, the
// Refresh asks GitHub nothing and returns the error the API answers with SOURCE_ACCESS.
func TestARefreshCoveredByARefusalInAnotherProcessAnswersWithTheRefusal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	startReads(t, importer)
	stalled := &fakeSource{t: t, files: validFiles(), commit: commitOne, installationID: 11, holdInstallations: true}
	holder := NewImporter(database, newGitHubClient(t, stalled.handler()), events.NewBroker())
	t.Cleanup(holder.Close)
	if err := holder.Pushed(ctx, archRepo, "main", nil); err != nil {
		t.Fatalf("Pushed answered %v; want nil", err)
	}
	stalled.installations.waitHeld(t)
	held := claimAndMarksOf(t, database)
	before := countsOf(fake)
	answered := syncInBackground(importer)
	awaitTheMarkBesideTheClaim(t, database, held, "the Refresh in the other process")
	stalled.branchMissing = true
	stalled.installations.releaseHeld(t)
	covered := waitForSync(t, answered, "the Refresh the other process's read covers")
	waitForPushWorkers(t, holder)
	if made := countsOf(fake).since(before); made != (gitHubCounts{}) {
		t.Fatalf("the Refresh the other process's read covers made %+v GitHub calls; want none", made)
	}

	fake.branchMissing = true
	_, own := importer.Sync(ctx, "CORE", archRepo)
	t.Logf("P1_RECEIVES covered_refusal covered_err=%v covered_access=%t own_err=%v own_access=%t",
		covered.err, IsAccessFailure(covered.err), own, IsAccessFailure(own))
	if !errors.Is(own, githubapp.ErrNoBranch) || !IsAccessFailure(own) {
		t.Fatalf("the Refresh that read the deleted branch itself answered %v; want the missing branch", own)
	}
	if covered.err == nil || !errors.Is(covered.err, githubapp.ErrNoBranch) || !IsAccessFailure(covered.err) ||
		covered.err.Error() != own.Error() {
		t.Fatalf("the Refresh the other process's read covers answered %v; want %v, the error of a Refresh that reads the deleted branch itself", covered.err, own)
	}
	if covered.source.LastError == nil || *covered.source.LastError != own.Error() {
		t.Fatalf("the Refresh the other process's read covers answered the row %+v; want its recorded refusal", covered.source)
	}

	// The class names the refusal while the row holds it, and a read that stores the notes clears
	// it with last_error.
	classOf := func() *string {
		t.Helper()
		var class *string
		if err := database.Pool.QueryRow(ctx, `select last_error_class from architecture_sources`).Scan(&class); err != nil {
			t.Fatalf("read the source's error class: %v", err)
		}
		return class
	}
	if class := classOf(); class == nil || *class != "no_branch" {
		t.Fatalf("after the read of the deleted branch the source's error class is %v; want no_branch", class)
	}
	fake.branchMissing = false
	if _, err := importer.Sync(ctx, "CORE", archRepo); err != nil {
		t.Fatalf("the Refresh after the branch came back answered %v; want nil", err)
	}
	if class := classOf(); class != nil {
		t.Fatalf("after a read stored the notes the source's error class is %q; want null", *class)
	}
}

// A Refresh another process's answer covers takes the GitHub App error that answer stored only while
// the row still holds that answer: a write of the release before records its own failure in
// last_error and leaves answered_at and last_error_class as they were, so the Refresh answers that
// failure with no class. Here a read of this release found the branch deleted (no_branch), and the
// release before then recorded a 503; the Refresh answers the 503, which the API answers as main
// does, and not with SOURCE_ACCESS.
func TestARefreshCoveredByAnAnswerTheReleaseBeforeReplacedTakesNoClassFromIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	startReads(t, importer)
	if _, err := database.Pool.Exec(ctx, `
		update architecture_sources set read_claim = 'a read in another process', read_claim_until = now() + interval '5 minutes'
	`); err != nil {
		t.Fatalf("hold the source with a read of another process: %v", err)
	}
	held := claimAndMarksOf(t, database)
	before := countsOf(fake)
	answered := syncInBackground(importer)
	awaitTheMarkBesideTheClaim(t, database, held, "the Refresh")

	const releaseBefore = "GET commits/main: status 503"
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writes: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `
		update architecture_sources
		set last_sync_at = now() - interval '1 second', answered_at = now() - interval '1 second', answered_marks = read_marks,
		    last_error = 'the branch does not exist: main on legion/arch', last_error_class = 'no_branch',
		    read_claim = null, read_claim_until = null, read_owed_at = null
	`); err != nil {
		t.Fatalf("store the other process's answer, the deleted branch: %v", err)
	}
	if _, err := tx.Exec(ctx, `update architecture_sources set last_sync_at = now(), last_error = $1`, releaseBefore); err != nil {
		t.Fatalf("record the release before's failure, as its recordFailure does: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the writes: %v", err)
	}

	covered := waitForSync(t, answered, "the Refresh the replaced answer covers")
	made := countsOf(fake).since(before)
	t.Logf("P1_RECEIVES covered_after_release_before err=%v no_branch=%t access=%t github=%+v",
		covered.err, errors.Is(covered.err, githubapp.ErrNoBranch), IsAccessFailure(covered.err), made)
	if made != (gitHubCounts{}) {
		t.Fatalf("the covered Refresh made %+v GitHub calls; want none", made)
	}
	if covered.err == nil || covered.err.Error() != releaseBefore {
		t.Fatalf("the covered Refresh answered %v; want %q, the failure the release before recorded", covered.err, releaseBefore)
	}
	if errors.Is(covered.err, githubapp.ErrNoBranch) || IsAccessFailure(covered.err) {
		t.Fatalf("the covered Refresh answered %v as the missing branch, the class of the answer the release before replaced; want no class", covered.err)
	}
}

// A push's read whose head lookup GitHub answers with a 503 is read again no sooner than 15 minutes
// later: a wake 14 minutes 30 seconds after the failure asks GitHub nothing, and a wake 15 minutes
// 10 seconds after it reads the source.
func TestAReadWhoseHeadLookupGitHubAnswersWithA503WaitsFifteenMinutes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	importer, database := newImporterFixture(t, fake)
	heads := &headCounter{next: fake.handler()}
	requests := countedRequests(t, importer, heads)
	heads.answerHeadWith(1, http.StatusServiceUnavailable)
	pushImport(t, importer)
	if recorded := recordedImport(t, database); !strings.Contains(recorded, " failed: ") {
		t.Fatalf("after the 503 the source records %s; want the failure", recorded)
	}
	failed := requests.receipts()
	wakeAfter := func(shift string) receipts {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `update architecture_sources set read_retry_at = read_retry_at - $1::interval`, shift); err != nil {
			t.Fatalf("move the retry time %s back: %v", shift, err)
		}
		drainOwed(t, importer)
		return requests.receipts().since(failed)
	}
	early := wakeAfter("14 minutes 30 seconds")
	t.Logf("P1_RECEIVES retry_within_14m30s charged=%d total=%d failed_read_charged=%d failed_read_total=%d", early.charged, early.total, failed.charged, failed.total)
	if early != (receipts{}) {
		t.Fatalf("a wake 14 minutes 30 seconds after the 503 sent GitHub %+v; want nothing before 15 minutes", early)
	}
	late := wakeAfter("40 seconds")
	if got := heads.heads.Load(); got != 2 || late.charged == 0 {
		t.Fatalf("a wake 15 minutes 10 seconds after the 503 made %d head lookups in all and sent %+v; want 2 and the read", got, late)
	}
	if recorded := recordedImport(t, database); recorded != commitOne {
		t.Fatalf("after the read at the retry time the source records %s; want an import of %s", recorded, commitOne)
	}
}

// slowPassReads is when the release before reads source X after a push at 0 whose read GitHub
// failed: its pass starts at most 5 minutes after the pass before it ends, here 10 seconds before the
// push, and spends 2 minutes on each of 5 sources before X, so it reads X every 15 minutes, until
// a read GitHub answers covers X for the hour after it. The head-only test compares the head with
// this schedule.
func slowPassReads(recovery, horizon time.Duration) []time.Duration {
	reads := []time.Duration{0}
	for at := 14*time.Minute + 50*time.Second; at <= horizon; at += 15 * time.Minute {
		reads = append(reads, at)
		if at >= recovery {
			break
		}
	}
	return reads
}

func readsBy(reads []time.Duration, end time.Duration) int {
	n := 0
	for _, at := range reads {
		if at <= end {
			n++
		}
	}
	return n
}

// Through an outage of GitHub's head lookups that a push's read meets, the retries read X no more
// often than the release before's slow pass does, in every window from 0 that ends at or after its
// first pass once GitHub answers again; through an outage of 35 minutes they read X less often than
// that pass does by then. Each minute of the outage moves the retry time a minute back.
func TestASlowPassOutageReadsXNoMoreOftenThanTheReleaseBefore(t *testing.T) {
	t.Parallel()
	const horizon = time.Hour
	for _, row := range []struct {
		name     string
		recovery time.Duration
		fewer    bool
	}{
		{"an outage of 10 minutes", 10 * time.Minute, false},
		{"an outage of 35 minutes", 35 * time.Minute, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			fake := &fakeSource{t: t, files: validFiles()}
			importer, database := newImporterFixture(t, fake)
			var outage atomic.Bool
			upstream := fake.handler()
			requests := countedRequests(t, importer, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if outage.Load() && r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/commits/") {
					writeStatus(w, http.StatusServiceUnavailable)
					return
				}
				upstream.ServeHTTP(w, r)
			}))
			started := time.Now()
			var reads []time.Duration
			readAt := func(at time.Duration, read func()) {
				t.Helper()
				outage.Store(at < row.recovery)
				before := requests.receipts()
				read()
				if sent := requests.receipts().since(before); sent.total > 0 {
					reads = append(reads, at)
					t.Logf("P1_SLOWPASS arm=head scenario=%s at=%s answered=%t charged=%d total=%d",
						strings.ReplaceAll(row.name, " ", "_"), at, !strings.Contains(recordedImport(t, database), " failed: "), sent.charged, sent.total)
				}
			}
			readAt(0, func() { pushImport(t, importer) })
			for at := time.Minute; at <= horizon; at += time.Minute {
				if _, err := database.Pool.Exec(ctx, `update architecture_sources set read_retry_at = read_retry_at - interval '1 minute'`); err != nil {
					t.Fatalf("move the retry time a minute back: %v", err)
				}
				readAt(at, func() { drainOwed(t, importer) })
			}
			if took := time.Since(started); took > 45*time.Second {
				t.Fatalf("the simulated hour took %v; want under 45s, so no retry time passed between its minutes", took)
			}
			if recorded := recordedImport(t, database); recorded != commitOne {
				t.Fatalf("after the outage the source records %s; want an import of %s", recorded, commitOne)
			}
			requireNothingOwed(t, database, "the read after the outage")

			before := slowPassReads(row.recovery, horizon)
			var firstPass time.Duration
			for _, at := range before {
				if at >= row.recovery {
					firstPass = at
					break
				}
			}
			t.Logf("P1_SLOWPASS_SCHEDULE scenario=%s head=%v release_before=%v first_pass_after_recovery=%s",
				strings.ReplaceAll(row.name, " ", "_"), reads, before, firstPass)
			for end := firstPass; end <= horizon; end += 10 * time.Second {
				if head, earlier := readsBy(reads, end), readsBy(before, end); head > earlier {
					t.Errorf("by %s the head read X %d times and the release before %d; want no more", end, head, earlier)
				}
			}
			if head, earlier := readsBy(reads, firstPass), readsBy(before, firstPass); row.fewer && head >= earlier {
				t.Errorf("by %s, the release before's first pass after the outage, the head read X %d times and the release before %d; want fewer",
					firstPass, head, earlier)
			}
		})
	}
}

// timedRead is a read that sent GitHub requests at a simulated time.
type timedRead struct {
	at   time.Duration
	sent receipts
}

func sentBy(reads []timedRead, end time.Duration) receipts {
	var sum receipts
	for _, read := range reads {
		if read.at <= end {
			sum.charged += read.sent.charged
			sum.total += read.sent.total
		}
	}
	return sum
}

// ageReads moves each time the reads wrote on the sources back by age, as if age passed, the copy
// of last_sync_at that kept parts carry included, and the end of a claim a read kept when the
// database failed it (endRead), so that claim ends as it would.
func ageReads(t *testing.T, database *store.Store, age time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update architecture_sources
		set last_sync_at = last_sync_at - $1::interval, succeeded_at = succeeded_at - $1::interval,
		    failed_tree_at = failed_tree_at - $1::interval, answered_at = answered_at - $1::interval,
		    read_owed_at = read_owed_at - $1::interval, read_retry_at = read_retry_at - $1::interval,
		    read_claim_until = read_claim_until - $1::interval,
		    `+agedSyncedAt+`
	`, strconv.Itoa(int(age.Seconds()))+" seconds"); err != nil {
		t.Fatalf("move the sources' times back by %s: %v", age, err)
	}
}

// outage is a source whose GitHub answers each request fails names with a 503 while on holds.
// answered counts by path the trees and blobs GitHub answered, and refused the 503s it sent. fake
// is its GitHub, whose branch a test may move.
type outage struct {
	fake     *fakeSource
	importer *Importer
	database *store.Store
	requests *allRequests
	on       atomic.Bool
	refused  atomic.Int64
	mu       sync.Mutex
	answered map[string]int
}

func newOutage(t *testing.T, files map[string]string, fails func(*http.Request) bool) *outage {
	t.Helper()
	fake := &fakeSource{t: t, files: files}
	o := &outage{fake: fake, answered: map[string]int{}}
	o.importer, o.database = newImporterFixture(t, fake)
	upstream := fake.handler()
	o.requests = countedRequests(t, o.importer, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o.on.Load() && r.Method == http.MethodGet && fails(r) {
			o.refused.Add(1)
			writeStatus(w, http.StatusServiceUnavailable)
			return
		}
		if strings.Contains(r.URL.Path, "/git/trees/") || strings.Contains(r.URL.Path, "/git/blobs/") {
			o.mu.Lock()
			o.answered[r.URL.Path]++
			o.mu.Unlock()
		}
		upstream.ServeHTTP(w, r)
	}))
	return o
}

// read runs read at the simulated time at, with the outage on before recovery, and adds what it
// sent GitHub to reads.
func (o *outage) read(t *testing.T, arm string, reads *[]timedRead, at, recovery time.Duration, read func()) {
	t.Helper()
	o.on.Store(at < recovery)
	before := o.requests.receipts()
	read()
	if sent := o.requests.receipts().since(before); sent.total > 0 {
		*reads = append(*reads, timedRead{at, sent})
		t.Logf("P1_RETRY_WINDOW arm=%s at=%s answered=%t charged=%d total=%d", arm, at,
			!strings.Contains(recordedImport(t, o.database), " failed: "), sent.charged, sent.total)
	}
}

// twoNotes and manyNotes are sets of 2 and of 60 notes; a read takes their blobs in name order.
func twoNotes() map[string]string {
	files := validFiles()
	delete(files, "api.md")
	return files
}

func manyNotes() map[string]string {
	files := map[string]string{}
	for n := range 60 {
		files[fmt.Sprintf("n%02d.md", n)] = fmt.Sprintf("---\ntitle: Note %02d\n---\nNote %02d.\n", n, n)
	}
	return files
}

func pathEnds(suffix string) func(*http.Request) bool {
	return func(r *http.Request) bool { return strings.HasSuffix(r.URL.Path, suffix) }
}

// mainsFailedPasses are the release before's passes, every 5 minutes, that an outage from a push
// at 0 to 15 minutes 5 seconds fails, with its passes 10 seconds into each 5 minutes; its pass at
// 15 minutes 10 seconds reads the source.
var mainsFailedPasses = []time.Duration{10 * time.Second, 5*time.Minute + 10*time.Second, 10*time.Minute + 10*time.Second}

// releaseBeforeReads is when the release before reads a source with its push intake's hold live,
// after a push whose read met that outage: at the push, at each pass the outage fails, at its pass
// at 15 minutes 10 seconds, and then at each pass once its last read is an hour old (syncCover),
// so each hour after that pass.
func releaseBeforeReads(horizon time.Duration) []time.Duration {
	reads := slices.Concat([]time.Duration{0}, mainsFailedPasses, []time.Duration{15*time.Minute + 10*time.Second})
	for at := time.Hour + 15*time.Minute + 10*time.Second; at <= horizon; at += time.Hour {
		reads = append(reads, at)
	}
	return reads
}

// A push's read meets an outage of one part of a read, the head lookup, a tree or a blob, that ends
// at 15 minutes 5 seconds, after the head's first retry at 15 minutes. The head reads at 0, at 15
// minutes and at 45 minutes, keeps each tree and blob a failed read got (read_parts) and asks
// GitHub again for no tree or blob it got; a retry asks first for the part that failed, and asks
// for the head only once that part answers. It is measured against two schedules of the release
// before: its real one, a pass every 5 minutes, which reads the source at each pass while the
// outage lasts (mainsFailedPasses); and a slow pass, 15 minutes apart, which reads it only at 0 and
// at 15 minutes 10 seconds. Both then read it each hour. Through the release before's hourly read
// at 1 hour 15 minutes 10 seconds, and through every later time to 24 hours, the head sends GitHub
// no more requests than either, charged and total, with 2 notes and with 60. This release's read
// at the same times, with no part kept, stands in for the release before's reads; the Job's
// control logs the release before's own. Each part is measured again with a process of another
// build reading the source from the minute after the read at 0, as in a rolling deploy (arm
// suffix _build_change): it takes the parts the read at 0 kept, so it costs no more; the release
// before's stand-in reads from a new process from its first read that both of its schedules
// count, at 15 minutes 10 seconds: a new process's first read sent one request more here, and the
// slow pass would drop the read that sent it.
func TestARetryAfterAnOutageEndingBeforeTheReleaseBeforesPassCostsNoMoreByItsHourlyRead(t *testing.T) {
	t.Parallel()
	const recovery = 15*time.Minute + 5*time.Second
	const horizon = 24 * time.Hour
	const hourlyRead = time.Hour + 15*time.Minute + 10*time.Second
	rows := []struct {
		name, arm   string
		files       map[string]string
		fails       func(*http.Request) bool
		buildChange bool
	}{
		{"the head lookup", "head_lookup", validFiles(), func(r *http.Request) bool { return strings.Contains(r.URL.Path, "/commits/") }, false},
		{"the .dispatch tree", "dispatch_tree", twoNotes(), pathEnds(":" + dispatchDir), false},
		{"the notes tree", "notes_tree", twoNotes(), pathEnds(":" + SourceDir), false},
		{"the first of 2 blobs", "first_of_2_blobs", twoNotes(), pathEnds("/git/blobs/blob-server.md"), false},
		{"the last of 2 blobs", "last_of_2_blobs", twoNotes(), pathEnds("/git/blobs/blob-store.md"), false},
		{"the first of 60 blobs", "first_of_60_blobs", manyNotes(), pathEnds("/git/blobs/blob-n00.md"), false},
		{"the last of 60 blobs", "last_of_60_blobs", manyNotes(), pathEnds("/git/blobs/blob-n59.md"), false},
	}
	for _, row := range slices.Clone(rows) {
		row.name, row.arm, row.buildChange = row.name+", then another build", row.arm+"_build_change", true
		rows = append(rows, row)
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			started := time.Now()
			head := newOutage(t, row.files, row.fails)
			var headReads []timedRead
			head.read(t, row.arm+"_head", &headReads, 0, recovery, func() { pushImport(t, head.importer) })
			reader := head.importer
			if row.buildChange {
				reader = anotherBuild(t, head.importer)
			}
			for at := time.Duration(0); at < horizon; {
				step := time.Minute
				if at >= 2*time.Hour {
					step = time.Hour
				}
				at += step
				ageReads(t, head.database, step)
				head.read(t, row.arm+"_head", &headReads, at, recovery, func() {
					if at%time.Hour == 0 {
						reader.markStale(context.Background())
					}
					drainOwed(t, reader)
				})
			}
			if took := time.Since(started); took > 45*time.Second {
				t.Fatalf("the simulated day took %v; want under 45s, so no retry time passed between its minutes", took)
			}
			if refused := head.refused.Load(); refused < 2 {
				t.Fatalf("GitHub refused %d requests of the head's reads; want the outage to fail the read at 0 and its retry at 15 minutes", refused)
			}

			// The release before keeps no part of a failed read: each of its reads starts with none.
			before := newOutage(t, row.files, row.fails)
			var beforeReads []timedRead
			previous := time.Duration(0)
			schedule := releaseBeforeReads(horizon)
			beforeReader := before.importer
			for _, at := range schedule {
				if row.buildChange && at > 0 && !slices.Contains(mainsFailedPasses, at) && beforeReader == before.importer {
					beforeReader = anotherBuild(t, before.importer)
				}
				ageReads(t, before.database, at-previous)
				previous = at
				if _, err := before.database.Pool.Exec(context.Background(), `update architecture_sources set read_parts = null`); err != nil {
					t.Fatalf("drop the kept parts, as the release before keeps none: %v", err)
				}
				before.read(t, row.arm+"_release_before", &beforeReads, at, recovery, func() { pushImport(t, beforeReader) })
			}
			if len(beforeReads) != len(schedule) {
				t.Fatalf("the release before's %d reads sent GitHub requests at %d of them; want every one", len(schedule), len(beforeReads))
			}
			slowPass := slices.DeleteFunc(slices.Clone(beforeReads), func(read timedRead) bool {
				return slices.Contains(mainsFailedPasses, read.at)
			})

			for _, model := range []struct {
				name  string
				reads []timedRead
			}{{"every_5_minutes", beforeReads}, {"slow_pass_15_minutes", slowPass}} {
				for _, end := range []time.Duration{45 * time.Minute, hourlyRead, horizon} {
					h, b := sentBy(headReads, end), sentBy(model.reads, end)
					t.Logf("P1_RETRY_WINDOW_SUM arm=%s model=%s through=%s head_charged=%d head_total=%d release_before_charged=%d release_before_total=%d",
						row.arm, model.name, end, h.charged, h.total, b.charged, b.total)
				}
				ends := []time.Duration{horizon}
				for _, read := range slices.Concat(headReads, model.reads) {
					if read.at >= hourlyRead {
						ends = append(ends, read.at)
					}
				}
				for _, end := range ends {
					if h, b := sentBy(headReads, end), sentBy(model.reads, end); h.charged > b.charged || h.total > b.total {
						t.Errorf("through %s the head sent GitHub %+v and the release before (%s) %+v; want no more, charged and total",
							end, h, model.name, b)
					}
				}
			}
			head.mu.Lock()
			for path, answers := range head.answered {
				if answers > 1 {
					t.Errorf("GitHub answered the head's reads %d times for %s; want once: a tree or blob a read got is kept", answers, path)
				}
			}
			head.mu.Unlock()
			var times []time.Duration
			for _, read := range headReads {
				times = append(times, read.at)
			}
			if want := []time.Duration{0, 15 * time.Minute, 45 * time.Minute}; !slices.Equal(times, want) {
				t.Errorf("the head read at %v; want %v", times, want)
			}
			if recorded := recordedImport(t, head.database); recorded != commitOne {
				t.Errorf("after the outage the head's source records %s; want an import of %s", recorded, commitOne)
			}
		})
	}
}

// A person's sync whose mark waits on the source's row, which a store of another source of the
// project holds, takes the claim at once when the lock ends. Its read runs to its own read time, 2
// minutes after that claim, not to the end of the call's 2 minutes, which the wait shortened: a
// read the call's end cut would record a failure GitHub never gave and read the source again 15
// minutes later, where main's sync reads it once.
func TestARefreshThatWaitedForTheSourcesRowReadsToItsOwnReadTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	start := time.Now()
	fake := &fakeSource{t: t, files: validFiles(), holdArchBlobs: true}
	importer, database := newImporterFixture(t, fake)
	deadlines := clocktest.New(start)
	importer.Clock = deadlines
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the store that holds the source's row: %v", err)
	}
	defer holder.Rollback(ctx)
	var holderPID int64
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatalf("read the backend of the store: %v", err)
	}
	if _, err := holder.Exec(ctx, `select 1 from architecture_sources where project_key = 'CORE' for update`); err != nil {
		t.Fatalf("lock the source's row, as a store of another source of the project does: %v", err)
	}
	answered := syncInBackground(importer)
	deadlines.AwaitArmedAt(t, "the Refresh's call deadline", start.Add(syncTimeout))
	testwait.Eventually(t, "the Refresh's mark to wait on the source's row", func() bool {
		var waiting bool
		err := database.Pool.QueryRow(ctx, `
			select exists (select 1 from pg_stat_activity
			               where datname = current_database() and $1::integer = any(pg_blocking_pids(pid)))
		`, holderPID).Scan(&waiting)
		return err == nil && waiting
	})
	deadlines.Advance(90 * time.Second)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("end the store that holds the source's row: %v", err)
	}
	fake.blobs.waitHeld(t)
	// Past the call's deadline, 2 minutes after it began; before the read's, 2 minutes after its claim.
	deadlines.Advance(time.Minute)
	fake.blobs.releaseHeld(t)
	answer := waitForSync(t, answered, "the Refresh that waited for the source's row")
	t.Logf("P1_RECEIVES refresh_after_row_wait err=%v", answer.err)
	if answer.err != nil || answer.source.LastCommit == nil || *answer.source.LastCommit != commitOne {
		t.Errorf("the Refresh answered %+v (err %v); want the row at %s", answer.source, answer.err, commitOne)
	}
	if row := claimedRowOf(t, database); row.failures != 0 || row.lastError != "-" || row.retry != "-" || row.lastCommit != commitOne {
		t.Errorf("after the Refresh the source holds %+v; want %s, no failure and no retry time", row, commitOne)
	}
}
