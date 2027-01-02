package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/githubsend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOnlyACurrentHeadAnswersStoredHeadDiscovery(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const former = "2222222222222222222222222222222222222222"
	const current = "3333333333333333333333333333333333333333"
	const never = "4444444444444444444444444444444444444444"
	at := time.Now()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: "acme/widgets", Number: 7, HeadSHA: current, HeadRef: "topic-7", BaseRef: "main", State: "open",
		AttributionSource: "none", AttributionComplete: true, Title: "the work",
		URL: "https://github.com/acme/widgets/pull/7", EventAt: &at,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', 7, $1)`, former); err != nil {
		t.Fatal(err)
	}
	var none HeadAnswers
	for _, row := range []struct {
		what, sha string
		stored    bool
	}{
		{"the current head", current, true},
		{"a former head", former, false},
		{"a commit no head of a stored pull request was", never, false},
	} {
		stored, _, err := HeadStoredAt(ctx, pool, "Acme/Widgets", row.sha, "", none)
		if err != nil {
			t.Fatal(err)
		}
		if stored != row.stored {
			t.Fatalf("HeadStoredAt at %s = %v, want %v", row.what, stored, row.stored)
		}
	}
}

func TestAStoredAnswerExpiresWithoutANewResult(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const sha = "5555555555555555555555555555555555555555"
	claimed := time.Now().UTC().Truncate(time.Second)
	end := CommitPullHeldUntil(sha, claimed)
	if err := RecordCommitPullAnswered(ctx, pool, "acme/widgets", sha, end, claimed, false); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		what     string
		at       time.Time
		answered bool
	}{
		{"an hour after it was answered", claimed.Add(time.Hour), true},
		{"a second before its hold ends", end.Add(-time.Second), true},
		{"when its hold ends", end, false},
		{"30 days after it was answered", claimed.Add(30 * 24 * time.Hour), false},
	} {
		answered, err := AnsweredCommitPulls(ctx, pool, []string{sha}, row.at)
		if err != nil {
			t.Fatal(err)
		}
		if _, found := answered[[2]string{"acme/widgets", sha}]; found != row.answered {
			t.Errorf("the answer of a commit with no result, read %s: answered %v, want %v (its hold ends at %s)", row.what, found, row.answered, end.Format(time.RFC3339))
		}
	}
}

const (
	cybermonklabsInstallation = 177587497
	otherInstallation         = 4242
)

// takeCommitPullReadAt takes the permit of a read's first request as takeCommitPullPermit does, in the minute of at, so a
// test can place takes either side of a clock hour.
func takeCommitPullReadAt(ctx context.Context, pool *store.Pool, installation int64, at time.Time) (taken bool, err error) {
	share := CommitPullShare(installation)
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := githubsend.Lock(ctx, tx, lockSendShares, share.Key); err != nil {
			return err
		}
		taken, err = chargeCommitPull(ctx, tx, share, at.Truncate(time.Minute), false, time.Time{})
		return err
	})
	return taken, err
}

// No 60 minutes hold more than CommitPullReadsPerHour commit-pulls reads of one installation, across
// a clock hour's turn too: the budget counts the minutes up to each read, not the clock hour's, and
// two minutes more, as a permit's send can go in the minute after the permit's and the database's
// clock can step a minute forward (INFRA-3663). Another installation's reads draw on their own
// budget. The database's minute of each take is given here as a literal (takeCommitPullReadAt),
// where production reads the database's clock.
func TestCommitPullReadsStayInTheBudgetInEveryRollingHour(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	start := time.Date(2026, 12, 26, 6, 59, 0, 0, time.UTC)
	var granted []time.Time
	take := func(installation int64, at time.Time) bool {
		t.Helper()
		taken, err := takeCommitPullReadAt(ctx, pool, installation, at)
		if err != nil {
			t.Fatal(err)
		}
		if taken && installation == cybermonklabsInstallation {
			granted = append(granted, at)
		}
		return taken
	}
	for read := range CommitPullReadsPerHour {
		if !take(cybermonklabsInstallation, start) {
			t.Fatalf("read %d of the minute was refused, want the first %d taken", read+1, CommitPullReadsPerHour)
		}
	}
	if take(cybermonklabsInstallation, start.Add(30*time.Second)) {
		t.Fatalf("read %d in one minute was taken, want refused", CommitPullReadsPerHour+1)
	}
	if !take(otherInstallation, start) {
		t.Fatal("another installation's read was refused, want its own budget")
	}
	for _, after := range []time.Duration{time.Minute, 59*time.Minute + 30*time.Second, 61*time.Minute + 30*time.Second, 62*time.Minute + 30*time.Second} {
		if take(cybermonklabsInstallation, start.Add(after)) {
			t.Fatalf("a read %s after %d reads was taken, want refused: the budget counts the 62 minutes before each read's minute, not the clock hour", after, CommitPullReadsPerHour)
		}
	}
	for read := range 10 {
		if !take(cybermonklabsInstallation, start.Add(63*time.Minute)) {
			t.Fatalf("read %d 63 minutes after the spent minute was refused, want taken", read+1)
		}
	}
	for index, from := range granted {
		within := 0
		for _, at := range granted[index:] {
			if at.Sub(from) < time.Hour {
				within++
			}
		}
		if within > CommitPullReadsPerHour {
			t.Fatalf("the 60 minutes from %s hold %d reads, want at most %d", from, within, CommitPullReadsPerHour)
		}
	}
}

// Readers on separate connections, as separate processes are, share one budget.
func TestConcurrentReadersShareTheCommitPullReadBudget(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	at := time.Date(2026, 12, 27, 1, 13, 0, 0, time.UTC)
	var mu sync.Mutex
	var wait sync.WaitGroup
	taken := 0
	for range 2 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for range CommitPullReadsPerHour * 3 / 4 {
				ok, err := takeCommitPullReadAt(ctx, pool, cybermonklabsInstallation, at)
				if err != nil {
					t.Error(err)
					return
				}
				if ok {
					mu.Lock()
					taken++
					mu.Unlock()
				}
			}
		}()
	}
	wait.Wait()
	if taken != CommitPullReadsPerHour {
		t.Fatalf("two readers of %d tries each took %d reads in one minute, want %d", CommitPullReadsPerHour*3/4, taken, CommitPullReadsPerHour)
	}
}

// A share of github_send_allowances counts only its own key, in its own window: a share of 4 uses in
// 65 minutes, as INFRA-7179's shares of the CI repair are, refuses a fifth use in the minute after
// the first four and 64 minutes after them, and takes one 65 minutes after them; Count adds uses
// past its limit, and GiveBack takes them back, also where the minute holds none. The commit-pulls
// share of the same installation keeps its own uses throughout.
func TestAGitHubSendShareCountsOnlyItsOwnKeyInItsOwnWindow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	leaveCommitPullPermits(t, ctx, pool, 7, 0)
	share := githubsend.Share{Key: "ci-repair:7", Limit: 4, Window: 65 * time.Minute}
	start := time.Date(2026, 12, 26, 6, 59, 0, 0, time.UTC)
	write := func(what string, do func(pgx.Tx) error) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := do(tx); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	take := func(at time.Time) bool {
		t.Helper()
		var taken bool
		write("take a use of the share", func(tx pgx.Tx) error {
			refused, err := githubsend.Take(ctx, tx, lockSendShares, at, share)
			taken = len(refused) == 0
			return err
		})
		return taken
	}
	held := func() map[int64]int {
		t.Helper()
		rows, err := pool.Query(ctx, `select minute, used from github_send_allowances where share = $1`, share.Key)
		if err != nil {
			t.Fatalf("read the share: %v", err)
		}
		defer rows.Close()
		minutes := map[int64]int{}
		for rows.Next() {
			var minute time.Time
			var used int
			if err := rows.Scan(&minute, &used); err != nil {
				t.Fatalf("read the share: %v", err)
			}
			minutes[minute.Unix()] = used
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the share: %v", err)
		}
		return minutes
	}
	for use := range 4 {
		if !take(start) {
			t.Fatalf("use %d of the share's 4 was refused, want taken", use+1)
		}
	}
	for _, after := range []time.Duration{time.Minute, 64 * time.Minute} {
		if take(start.Add(after)) {
			t.Fatalf("a fifth use %s after the first four was taken, want refused: the share counts its 65 minutes", after)
		}
	}
	later := start.Add(65 * time.Minute)
	if !take(later) {
		t.Fatal("a use 65 minutes after the first four was refused, want taken: they have left the share's window")
	}
	if minutes := held(); len(minutes) != 1 || minutes[later.Unix()] != 1 {
		t.Fatalf("the share holds %v uses by Unix minute, want one use at %d: the minutes before its window deleted", minutes, later.Unix())
	}
	for range 4 {
		write("count a use of the share", func(tx pgx.Tx) error { return githubsend.Count(ctx, tx, lockSendShares, later, share) })
	}
	if minutes := held(); minutes[later.Unix()] != 5 {
		t.Fatalf("the share holds %v uses by Unix minute after four counted uses, want 5 at %d: a counted use has no limit", minutes, later.Unix())
	}
	if take(later) {
		t.Fatal("a use was taken while the share's window holds 5 of its 4, want refused")
	}
	giveBack := func() {
		t.Helper()
		write("give back a use of the share", func(tx pgx.Tx) error { return githubsend.GiveBack(ctx, tx, lockSendShares, later, share) })
	}
	giveBack()
	if minutes := held(); len(minutes) != 1 || minutes[later.Unix()] != 4 {
		t.Fatalf("the share holds %v uses by Unix minute after one use given back, want 4 at %d: a give-back takes back one use", minutes, later.Unix())
	}
	for range 5 {
		giveBack()
	}
	if minutes := held(); len(minutes) != 0 {
		t.Fatalf("the share holds %v uses by Unix minute after six uses given back, want none", minutes)
	}
	if taken := commitPullPermitsByInstallation(t, ctx, pool)[7]; taken != CommitPullReadsPerHour {
		t.Fatalf("installation 7's commit-pulls share holds %d permits, want its %d: another share's uses are its own", taken, CommitPullReadsPerHour)
	}
	write("refuse a share whose window is not whole minutes", func(tx pgx.Tx) error {
		if _, err := githubsend.Take(ctx, tx, lockSendShares, later, githubsend.Share{Key: "ci-repair:7", Limit: 4, Window: 90 * time.Second}); err == nil {
			return errors.New("a share of 90 seconds was taken from, want an error")
		}
		return nil
	})
}

// A set of github_send_allowances shares takes a use of each share, or of none. A set with room in
// each share takes its uses. A set where one share is full answers that share, takes nothing from any
// share of the set, and leaves the transaction usable: a take after it in the same transaction
// commits. Each share keeps its own window in a set. A give-back takes back a use of each share of
// the set, and the row of a share's last use goes; where the minute holds none, it takes back nothing.
// A counted use has no limit. A transaction that writes more than once locks its shares first, in one
// Lock, and its writes then ask no lock that it does not hold.
func TestASetOfGitHubSendSharesTakesAUseOfEachShareOrOfNone(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	repairs := githubsend.Share{Key: "ci-repairs", Limit: 3, Window: 65 * time.Minute}
	loops := githubsend.Share{Key: "ci-loops", Limit: 2, Window: 65 * time.Minute}
	loopBursts := githubsend.Share{Key: "ci-loops-5m", Limit: 2, Window: 5 * time.Minute}
	passes := githubsend.Share{Key: "ci-status-passes:7", Limit: 1, Window: 65 * time.Minute}
	start := time.Date(2026, 12, 26, 6, 59, 0, 0, time.UTC)
	at := func(after time.Duration) int64 { return start.Add(after).Unix() }
	write := func(what string, do func(pgx.Tx) error) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := do(tx); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("%s: commit: %v", what, err)
		}
	}
	locks := func(tx pgx.Tx) int {
		t.Helper()
		var held int
		if err := tx.QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory' and pid = pg_backend_pid()`).Scan(&held); err != nil {
			t.Fatalf("read the transaction's advisory locks: %v", err)
		}
		return held
	}
	take := func(tx pgx.Tx, after time.Duration, shares ...githubsend.Share) []string {
		t.Helper()
		refused, err := githubsend.Take(ctx, tx, lockSendShares, start.Add(after), shares...)
		if err != nil {
			t.Fatalf("take a use of each of %v: %v", shares, err)
		}
		keys := []string{}
		for _, share := range refused {
			keys = append(keys, share.Key)
		}
		return keys
	}
	held := func() map[string]map[int64]int64 {
		t.Helper()
		rows, err := pool.Query(ctx, `select share, minute, used from github_send_allowances where share like 'ci-%'`)
		if err != nil {
			t.Fatalf("read the shares: %v", err)
		}
		defer rows.Close()
		shares := map[string]map[int64]int64{}
		for rows.Next() {
			var key string
			var minute time.Time
			var used int64
			if err := rows.Scan(&key, &minute, &used); err != nil {
				t.Fatalf("read the shares: %v", err)
			}
			if shares[key] == nil {
				shares[key] = map[int64]int64{}
			}
			shares[key][minute.Unix()] = used
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the shares: %v", err)
		}
		return shares
	}
	want := func(when string, expected map[string]map[int64]int64) {
		t.Helper()
		if got := held(); !maps.EqualFunc(got, expected, func(a, b map[int64]int64) bool { return maps.Equal(a, b) }) {
			t.Fatalf("%s: the shares hold %v uses by Unix minute, want %v", when, got, expected)
		}
	}

	write("take a set that fits", func(tx pgx.Tx) error {
		if refused := take(tx, 0, repairs, loops, loopBursts); len(refused) != 0 {
			return fmt.Errorf("a set of three empty shares refused %v, want taken", refused)
		}
		return nil
	})
	want("after a set that fits", map[string]map[int64]int64{
		repairs.Key: {at(0): 1}, loops.Key: {at(0): 1}, loopBursts.Key: {at(0): 1},
	})

	write("take a set that does not fit, then go on in the same transaction", func(tx pgx.Tx) error {
		if err := githubsend.Lock(ctx, tx, lockSendShares, repairs.Key, loops.Key, loopBursts.Key, passes.Key); err != nil {
			return err
		}
		locked := locks(tx)
		if refused := take(tx, time.Minute, loopBursts); len(refused) != 0 {
			return fmt.Errorf("the last of 2 loops in 5 minutes refused %v, want taken", refused)
		}
		if refused := take(tx, time.Minute, repairs, loops, loopBursts); !slices.Equal(refused, []string{loopBursts.Key}) {
			return fmt.Errorf("a set whose 5-minute share of 2 holds 2 refused %v, want %s alone", refused, loopBursts.Key)
		}
		if refused := take(tx, time.Minute, passes); len(refused) != 0 {
			return fmt.Errorf("the one use of a pass share refused %v after the refused set in the transaction, want taken", refused)
		}
		if refused := take(tx, time.Minute, passes); !slices.Equal(refused, []string{passes.Key}) {
			return fmt.Errorf("a second use of a pass share of 1 refused %v, want %s", refused, passes.Key)
		}
		if after := locks(tx); locked == 0 || after != locked {
			return fmt.Errorf("the transaction holds %d advisory locks after its one Lock and %d after its takes, want the same number, above 0", locked, after)
		}
		return nil
	})
	want("after a refused set and a take in its transaction", map[string]map[int64]int64{
		repairs.Key: {at(0): 1}, loops.Key: {at(0): 1}, loopBursts.Key: {at(0): 1, at(time.Minute): 1}, passes.Key: {at(time.Minute): 1},
	})

	write("take a set as its shares' windows move", func(tx pgx.Tx) error {
		if err := githubsend.Lock(ctx, tx, lockSendShares, loops.Key, loopBursts.Key); err != nil {
			return err
		}
		if refused := take(tx, 4*time.Minute, loops, loopBursts); !slices.Equal(refused, []string{loopBursts.Key}) {
			return fmt.Errorf("a loop 4 minutes later, in a 5-minute window that holds 2 of 2, refused %v, want %s alone", refused, loopBursts.Key)
		}
		if refused := take(tx, 6*time.Minute, loops, loopBursts); len(refused) != 0 {
			return fmt.Errorf("a loop 6 minutes later refused %v, want taken: the 5-minute window has emptied, the 65-minute one holds 1 of 2", refused)
		}
		if refused := take(tx, 6*time.Minute, loops, loopBursts); !slices.Equal(refused, []string{loops.Key}) {
			return fmt.Errorf("a second loop 6 minutes later, where the 65-minute window holds 2 of 2 and the 5-minute one 1 of 2, refused %v, want %s alone: each share reads its own window", refused, loops.Key)
		}
		return nil
	})
	want("after each share's own window", map[string]map[int64]int64{
		repairs.Key: {at(0): 1}, loops.Key: {at(0): 1, at(6 * time.Minute): 1}, loopBursts.Key: {at(6 * time.Minute): 1}, passes.Key: {at(time.Minute): 1},
	})

	write("take a second repair in the first minute", func(tx pgx.Tx) error {
		if refused := take(tx, 0, repairs); len(refused) != 0 {
			return fmt.Errorf("the second of 3 repairs refused %v, want taken", refused)
		}
		return nil
	})
	giveBack := func(tx pgx.Tx) error { return githubsend.GiveBack(ctx, tx, lockSendShares, start, repairs, loops) }
	write("give back a use of two shares", giveBack)
	want("after one of 2 repairs and the minute's one loop given back", map[string]map[int64]int64{
		repairs.Key: {at(0): 1}, loops.Key: {at(6 * time.Minute): 1}, loopBursts.Key: {at(6 * time.Minute): 1}, passes.Key: {at(time.Minute): 1},
	})
	write("give back a use of two shares, where the minute holds one of them", giveBack)
	want("after the minute's last repair given back, and no loop", map[string]map[int64]int64{
		loops.Key: {at(6 * time.Minute): 1}, loopBursts.Key: {at(6 * time.Minute): 1}, passes.Key: {at(time.Minute): 1},
	})

	write("take the whole repair share, and count loops past their limit", func(tx pgx.Tx) error {
		if err := githubsend.Lock(ctx, tx, lockSendShares, repairs.Key, loopBursts.Key); err != nil {
			return err
		}
		for use := range 3 {
			if refused := take(tx, 7*time.Minute, repairs); len(refused) != 0 {
				return fmt.Errorf("repair %d of 3 after the give-backs refused %v, want taken", use+1, refused)
			}
		}
		for range 2 {
			if err := githubsend.Count(ctx, tx, lockSendShares, start.Add(7*time.Minute), loopBursts); err != nil {
				return err
			}
		}
		return nil
	})
	want("after the whole repair share and 2 counted loops", map[string]map[int64]int64{
		repairs.Key: {at(7 * time.Minute): 3}, loops.Key: {at(6 * time.Minute): 1},
		loopBursts.Key: {at(6 * time.Minute): 1, at(7 * time.Minute): 2}, passes.Key: {at(time.Minute): 1},
	})
}

// installationSends counts the requests a fake GitHub receives with an installation token, by the
// installation of that token (installationIDFromToken). The App's own requests, an installation
// lookup or a token mint, carry the App's key and are not counted.
type installationSends struct {
	mu   sync.Mutex
	sent map[int64]int
}

func (s *installationSends) record(r *http.Request) {
	if !strings.HasPrefix(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "ghs_fake_") {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sent == nil {
		s.sent = map[int64]int{}
	}
	s.sent[installationIDFromToken(r)]++
}

func (s *installationSends) snapshot() map[int64]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.sent)
}

func commitPullPermitsByInstallation(t *testing.T, ctx context.Context, pool *store.Pool) map[int64]int {
	t.Helper()
	rows, err := pool.Query(ctx, `
		select split_part(share, ':', 2)::bigint, sum(used)::integer from github_send_allowances
		where share like 'commit-pulls:%' group by 1
	`)
	if err != nil {
		t.Fatalf("read the commit-pulls budget: %v", err)
	}
	defer rows.Close()
	charged := map[int64]int{}
	for rows.Next() {
		var installation int64
		var used int
		if err := rows.Scan(&installation, &used); err != nil {
			t.Fatalf("read the commit-pulls budget: %v", err)
		}
		charged[installation] = used
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the commit-pulls budget: %v", err)
	}
	return charged
}

func commitPullPermitsTaken(t *testing.T, ctx context.Context, pool *store.Pool) int64 {
	t.Helper()
	var used int64
	if err := pool.QueryRow(ctx, `select coalesce(sum(used), 0) from github_send_allowances where share like 'commit-pulls:%'`).Scan(&used); err != nil {
		t.Fatalf("read the commit-pulls budget: %v", err)
	}
	return used
}

// leaveCommitPullPermits spends all but left of installation's budget in the database's minute.
func leaveCommitPullPermits(t *testing.T, ctx context.Context, pool *store.Pool, installation int64, left int) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into github_send_allowances values ($1, date_trunc('minute', now()), $2)`,
		CommitPullShare(installation).Key, CommitPullReadsPerHour-left); err != nil {
		t.Fatalf("spend the commit-pulls budget of installation %d: %v", installation, err)
	}
}

// knowCommitPullInstallation has client resolve repo's installation and mint its token, as an
// earlier read of repo by client does, so client holds that installation
// (githubapp.Client.KnownInstallation) and its next read of repo asks that installation's budget.
func knowCommitPullInstallation(t *testing.T, client *githubapp.Client, repo string) {
	t.Helper()
	owner, name, _ := strings.Cut(repo, "/")
	if _, err := client.RepositoryToken(t.Context(), owner, name); err != nil {
		t.Fatalf("resolve %s's installation: %v", repo, err)
	}
	if _, known := client.KnownInstallation(owner, name); !known {
		t.Fatalf("the client holds no installation for %s once it resolved it", repo)
	}
}

// Each request a commit-pulls read sends takes one permit, of the installation whose token sends
// it: a fork's commit whose pull request is its parent's charges the fork's installation for the
// fork's own pages and its parent's name, and the parent's installation for the parent's commits.
// Two spellings of one repository charge its one installation (INFRA-3663).
func TestEachRequestOfACommitPullsReadTakesAPermitOfItsTokensInstallation(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 6)
	const sha = "6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a"
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/upstream/widgets/installation", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"id": 2, "app_slug": "delivery-test", "permissions": fake.permissions})
	})
	serveForkOf(t, fake, forkRepo, parentRepo)
	serveForkOf(t, fake, "Acme/Widgets", parentRepo)
	listed := func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{parentPullJSON(41, "Tidy the popup", "fix", sha, "open")})
	}
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", listed)
	fake.handle("GET /repos/Acme/Widgets/commits/{sha}/pulls", listed)
	fake.handle("GET /repos/upstream/widgets/pulls/41/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{"sha": sha, "commit": map[string]any{"message": "fix: the popup\n\nDispatch: " + issue}}})
	})
	var sends installationSends
	client := newAppClient(t, githubtest.Spec{Record: sends.record, Handle: fake.mux.ServeHTTP})
	for _, spelling := range []string{forkRepo, "Acme/Widgets"} {
		if _, err := NewAttributor().ReadCommitPulls(ctx, pool, client, nil, spelling, sha, time.Now()); errors.Is(err, ErrCommitPullPaced) {
			t.Fatalf("the read of %s at the fork's commit was paced with the budget unspent: %v", spelling, err)
		}
	}
	sent := sends.snapshot()
	if sent[1] == 0 || sent[2] == 0 {
		t.Fatalf("the reads sent %v requests by installation, want some on the fork's installation 1 and on the parent's 2", sent)
	}
	if charged := commitPullPermitsByInstallation(t, ctx, pool); !maps.Equal(charged, sent) {
		t.Fatalf("the budget charged %v permits by installation, want one for each request sent, %v", charged, sent)
	}
}

// A commit-pulls read takes a permit for each page it asks for, and the budget refuses none after
// its first: where the budget holds two permits and GitHub lists the commit's pull requests on three
// pages, the read sends the three pages, the last past the budget, which counts each (INFRA-3663).
func TestACommitPullsReadTakesAPermitForEachPage(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const sha = "7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b"
	fake := newFakeGitHub(t)
	var pages atomic.Int32
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		pages.Add(1)
		page, _ := strconv.Atoi(cmp.Or(r.URL.Query().Get("page"), "1"))
		if page < 3 {
			scheme := "http"
			if r.TLS != nil {
				scheme = "https"
			}
			w.Header().Set("Link", fmt.Sprintf(`<%s://%s%s?per_page=30&page=%d>; rel="next"`, scheme, r.Host, r.URL.Path, page+1))
		}
		mustEncode(t, w, []any{})
	})
	client := fake.newTestClient()
	knowCommitPullInstallation(t, client, "acme/widgets")
	leaveCommitPullPermits(t, ctx, pool, 1, 2)
	pulls, err := NewAttributor().ReadCommitPulls(ctx, pool, client, nil, "acme/widgets", sha, time.Now())
	if err != nil || len(pulls.Heads) != 0 {
		t.Fatalf("a read of three empty pages with two permits left answered %d pull requests and %v, want none and no error", len(pulls.Heads), err)
	}
	if sent := pages.Load(); sent != 3 {
		t.Fatalf("the read sent %d pages with two permits left, want 3: the budget refuses no request after a read's first", sent)
	}
	if taken := commitPullPermitsTaken(t, ctx, pool); taken != CommitPullReadsPerHour+1 {
		t.Fatalf("the budget holds %d permits after the read sent three pages on its last two, want %d: one for each page", taken, CommitPullReadsPerHour+1)
	}
}

// A page GitHub answers 502 and the read asks for again takes a permit for each try (INFRA-3663).
func TestARetriedPageTakesAPermitForEachTry(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const sha = "8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c"
	fake := newFakeGitHub(t)
	var tries atomic.Int32
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		if tries.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, `{"message":"Bad Gateway"}`)
			return
		}
		mustEncode(t, w, []any{})
	})
	if _, err := NewAttributor().ReadCommitPulls(ctx, pool, fake.newTestClient(), nil, "acme/widgets", sha, time.Now()); err != nil {
		t.Fatalf("read a page GitHub answered 502 and then 200: %v", err)
	}
	if sent := tries.Load(); sent != 2 {
		t.Fatalf("the read sent the page %d times, want 2: a 502 and its retry", sent)
	}
	if taken := commitPullPermitsTaken(t, ctx, pool); taken != 2 {
		t.Fatalf("the budget holds %d permits after a page that took two tries, want 2", taken)
	}
}

// A request the transport sends again below the permit takes a permit for each send: net/http sends
// a GET again on a new connection where the reused one closed after the request went out and before
// GitHub answered, and GitHub may have read both (INFRA-3663). The first read leaves a kept-alive
// connection; the fake GitHub closes it on the second read's first send, after reading the request.
func TestARequestTheTransportSendsAgainTakesAPermitForEachSend(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const kept = "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d"
	const sha = "aeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeae"
	fake := newFakeGitHub(t)
	var sends atomic.Int32
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("sha") == sha && sends.Add(1) == 1 {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("take the connection of the first send: %v", err)
				return
			}
			_ = conn.Close()
			return
		}
		mustEncode(t, w, []any{})
	})
	client := fake.newTestClient()
	attributor := NewAttributor()
	if _, err := attributor.ReadCommitPulls(ctx, pool, client, nil, "acme/widgets", kept, time.Now()); err != nil {
		t.Fatalf("read the commit whose answer leaves a kept-alive connection: %v", err)
	}
	before := commitPullPermitsTaken(t, ctx, pool)
	if _, err := attributor.ReadCommitPulls(ctx, pool, client, nil, "acme/widgets", sha, time.Now()); err != nil {
		t.Fatalf("read the commit whose first send lost its connection: %v", err)
	}
	if sent := sends.Load(); sent != 2 {
		t.Fatalf("GitHub received the commit's request %d times, want 2: the send whose connection closed and the transport's own send again", sent)
	}
	if taken := commitPullPermitsTaken(t, ctx, pool) - before; taken != 2 {
		t.Fatalf("the read took %d permits for the 2 sends GitHub received, want one for each send", taken)
	}
}

// Two commit-pulls reads of one results read share its memo of a pull request's commits
// (CommitMessageReads): one reads them and the other waits for that answer. Where the reads' own
// pages take the budget's last two permits, the one request for the pull request's commits goes
// past the budget, and both reads answer the pull request (INFRA-3663). GitHub answers neither page
// until both are asked, so both reads take their first permits before either reads the commits.
func TestReadsSharingACommitReadPastTheBudgetBothAnswerIt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedProjectRepository(t, ctx, pool, "GDGT", "Gadgets", gadgetsRepo)
	const number = 62
	const before = "5555555555555555555555555555555555555555"
	fake := newFakeGitHub(t)
	var pages atomic.Int32
	bothAsked := make(chan struct{})
	fake.handle("GET /repos/acme/gadgets/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		if pages.Add(1) == 2 {
			close(bothAsked)
		}
		select {
		case <-bothAsked:
		case <-time.After(30 * time.Second):
			t.Errorf("the other read's page never came: the two reads did not run side by side")
		case <-r.Context().Done():
			return
		}
		mustEncode(t, w, []any{headReadPullJSON(number, false)})
	})
	var commitReads atomic.Int32
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, _ *http.Request) {
		commitReads.Add(1)
		mustEncode(t, w, []any{headReadCommit(headReadX, "feat: the work")})
	})
	client := fake.newTestClient()
	knowCommitPullInstallation(t, client, gadgetsRepo)
	leaveCommitPullPermits(t, ctx, pool, 1, 2)
	messages := &CommitMessageReads{}
	shas := []string{before, headReadX}
	pulls := make([]CommitPulls, len(shas))
	errs := make([]error, len(shas))
	var reads sync.WaitGroup
	for index, sha := range shas {
		reads.Go(func() {
			pulls[index], errs[index] = NewAttributor().ReadCommitPulls(ctx, pool, client, messages, gadgetsRepo, sha, time.Now())
		})
	}
	reads.Wait()
	for index, sha := range shas {
		if errs[index] != nil || len(pulls[index].Heads) != 1 {
			t.Errorf("the read at %s answered %d pull requests and %v, want #%d and no error", sha, len(pulls[index].Heads), errs[index], number)
		}
	}
	if sent := commitReads.Load(); sent != 1 {
		t.Errorf("GitHub was asked for #%d's commits %d times, want once, by one read for both", number, sent)
	}
	if taken := commitPullPermitsTaken(t, ctx, pool); taken != CommitPullReadsPerHour+1 {
		t.Errorf("the budget holds %d permits after two pages and one commit read on its last two, want %d", taken, CommitPullReadsPerHour+1)
	}
}

// A send the transport would make again takes a permit before it goes, as each first send does, and
// the budget refuses it no more than any other request after a read's first: two reads whose first
// sends take the hour's last two permits and lose their kept-alive connections send again, the
// budget counts each send, both reads answer, and the next read sends nothing (INFRA-3663).
func TestASendAgainPastTheBudgetIsCountedAndTheNextReadSendsNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const warmA = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"
	const warmB = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"
	const shaA = "d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6"
	const shaB = "d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7"
	const next = "e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8"
	meet := func(left *atomic.Int32, all chan struct{}, what string) {
		if left.Add(-1) == 0 {
			close(all)
		}
		select {
		case <-all:
		case <-time.After(10 * time.Second):
			t.Errorf("%s: the other request did not arrive", what)
		}
	}
	var warmLeft, firstLeft atomic.Int32
	warmLeft.Store(2)
	firstLeft.Store(2)
	warmAll, firstAll := make(chan struct{}), make(chan struct{})
	var sendsA, sendsB, nextSends atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		sends := &sendsA
		switch r.PathValue("sha") {
		case warmA, warmB:
			meet(&warmLeft, warmAll, "the warm reads, which leave two kept-alive connections")
			mustEncode(t, w, []any{})
			return
		case next:
			nextSends.Add(1)
			mustEncode(t, w, []any{})
			return
		case shaB:
			sends = &sendsB
		}
		if sends.Add(1) == 1 {
			meet(&firstLeft, firstAll, "the first sends, both in flight on the last permits")
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("take the connection of a first send: %v", err)
				return
			}
			_ = conn.Close()
			return
		}
		mustEncode(t, w, []any{})
	})
	client := fake.newTestClient()
	attributor := NewAttributor()
	readTogether := func(shas ...string) []error {
		errs := make([]error, len(shas))
		var group sync.WaitGroup
		for index, sha := range shas {
			group.Add(1)
			go func(index int, sha string) {
				defer group.Done()
				_, errs[index] = attributor.ReadCommitPulls(ctx, pool, client, nil, "acme/widgets", sha, time.Now())
			}(index, sha)
		}
		group.Wait()
		return errs
	}
	if err := errors.Join(readTogether(warmA, warmB)...); err != nil {
		t.Fatalf("read the two commits whose answers leave two kept-alive connections: %v", err)
	}
	if _, err := pool.Exec(ctx, `delete from github_send_allowances`); err != nil {
		t.Fatal(err)
	}
	leaveCommitPullPermits(t, ctx, pool, 1, 2)
	errs := readTogether(shaA, shaB)
	if a, b := sendsA.Load(), sendsB.Load(); a != 2 || b != 2 {
		t.Fatalf("GitHub received the two commits' requests %d and %d times, want twice each: the send that lost its connection and the transport's send again", a, b)
	}
	if taken := commitPullPermitsTaken(t, ctx, pool); taken != CommitPullReadsPerHour+2 {
		t.Fatalf("the budget holds %d permits, want %d: one for each of the four sends on the last two", taken, CommitPullReadsPerHour+2)
	}
	if err := errors.Join(errs...); err != nil {
		t.Errorf("the reads whose sends again went past the budget answered %v, want their answers", err)
	}
	if _, err := attributor.ReadCommitPulls(ctx, pool, client, nil, "acme/widgets", next, time.Now()); !errors.Is(err, ErrCommitPullPaced) {
		t.Fatalf("the read after the budget was spent answered %v, want ErrCommitPullPaced", err)
	}
	if sent := nextSends.Load(); sent != 0 {
		t.Fatalf("the paced read sent %d requests, want 0", sent)
	}
}

// minuteEndReads is what readAroundAMinuteEnd saw: each later read's answer, and the most sends any
// 60 minutes of the moments GitHub received them hold.
type minuteEndReads struct {
	early, again, later error
	most                int
}

// readAroundAMinuteEnd takes one permit 100 ms before a minute ends and sends it 500 ms after, then
// takes the hour's other 1,999 permits in the next minute and sends them a second after it ends.
// It steps the database's clock forward by step, then reads 100 ms and 200 ms past the hour from
// that minute's end, and two minutes after that. The test's clock stands in for the database's
// (takeCommitPullReadAt) and for the moment GitHub receives each send.
func readAroundAMinuteEnd(t *testing.T, step time.Duration) minuteEndReads {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	boundary := time.Date(2026, 12, 26, 7, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var now time.Time
	var late, ahead time.Duration
	var sent []time.Time
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		sent = append(sent, now.Add(late))
		mu.Unlock()
		mustEncode(t, w, []any{})
	})
	client := fake.newTestClient()
	permits := githubapp.WithRESTInstallationPermit(ctx, func(ctx context.Context, installation int64) error {
		mu.Lock()
		at := now.Add(ahead)
		mu.Unlock()
		taken, err := takeCommitPullReadAt(ctx, pool, installation, at)
		if err != nil {
			return err
		}
		if !taken {
			return ErrCommitPullPaced
		}
		return nil
	})
	read := func(sha string, at time.Time, delay time.Duration) error {
		mu.Lock()
		now, late = at, delay
		mu.Unlock()
		return client.ListCommitPullRequests(permits, "acme", "widgets", sha, 1, nil, func([]byte) error { return nil })
	}
	if err := read("a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9", boundary.Add(-100*time.Millisecond), 600*time.Millisecond); err != nil {
		t.Fatalf("the read whose permit is taken 100 ms before %s: %v", boundary.Format(time.TimeOnly), err)
	}
	if _, err := pool.Exec(ctx, `insert into github_send_allowances values ($1, $2, $3)`, CommitPullShare(1).Key, boundary, CommitPullReadsPerHour-1); err != nil {
		t.Fatalf("take the hour's other permits: %v", err)
	}
	mu.Lock()
	for range CommitPullReadsPerHour - 1 {
		sent = append(sent, boundary.Add(time.Second))
	}
	ahead = step
	mu.Unlock()
	var reads minuteEndReads
	reads.early = read("b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9", boundary.Add(time.Hour+100*time.Millisecond), 0)
	reads.again = read("d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9", boundary.Add(time.Hour+200*time.Millisecond), 0)
	reads.later = read("c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9", boundary.Add(time.Hour+2*time.Minute+100*time.Millisecond), 0)
	mu.Lock()
	defer mu.Unlock()
	for _, from := range sent {
		within := 0
		for _, at := range sent {
			if !at.Before(from) && at.Sub(from) < time.Hour {
				within++
			}
		}
		reads.most = max(reads.most, within)
	}
	return reads
}

// A send can go in the minute after its permit's, and no 60 minutes of sends hold more than
// CommitPullReadsPerHour still, also where the database's clock steps a minute forward: a request
// whose permit is taken 100 ms before a minute ends and whose send goes 500 ms after it, with the
// hour's other 1,999 sends a second after it, leaves no permit for a read 100 ms past the hour from
// that minute's end, while the first send is still in the last 60 minutes; a read two minutes later
// is taken (INFRA-3663).
func TestASendInTheMinuteAfterItsPermitStaysInTheBudget(t *testing.T) {
	t.Parallel()
	for _, step := range []time.Duration{0, time.Minute} {
		t.Run(fmt.Sprintf("the database's clock stepped %s forward", step), func(t *testing.T) {
			t.Parallel()
			reads := readAroundAMinuteEnd(t, step)
			if reads.most > CommitPullReadsPerHour {
				t.Errorf("some 60 minutes hold %d sends, want at most %d", reads.most, CommitPullReadsPerHour)
			}
			if reads.early == nil || reads.again == nil {
				t.Errorf("the reads 100 and 200 ms past the hour from the minute's end answered %v and %v, want both refused: the first send is still in their last 60 minutes", reads.early, reads.again)
			}
			if reads.later != nil {
				t.Errorf("the read two minutes later answered %v, want it sent", reads.later)
			}
		})
	}
}

// A forward step of the database's clock of more than a minute counts the oldest minutes of the
// budget no more before their sends leave the last 60 minutes, and admits their permits again once:
// with a step of two minutes, the one permit taken in the minute before the hour's other 1,999 is
// dropped, so the read 100 ms past the hour from that minute's end is taken and those 60 minutes
// hold 2,001 sends, and the read after it is refused (INFRA-3663: the bound the pull request states).
func TestAClockStepOfTwoMinutesAdmitsTheDroppedMinutesPermitsOnce(t *testing.T) {
	t.Parallel()
	reads := readAroundAMinuteEnd(t, 2*time.Minute)
	if reads.most != CommitPullReadsPerHour+1 {
		t.Errorf("the most sends any 60 minutes hold is %d, want %d: the dropped minute's one permit admitted once", reads.most, CommitPullReadsPerHour+1)
	}
	if reads.early != nil {
		t.Errorf("the read 100 ms past the hour answered %v, want it sent on the dropped minute's permit", reads.early)
	}
	if reads.again == nil {
		t.Error("the read 200 ms past the hour was sent, want refused: the dropped minute's permit is admitted once")
	}
	if reads.later != nil {
		t.Errorf("the read two minutes later answered %v, want it sent", reads.later)
	}
}

// sendDeadlines is a transport that keeps the end of the context each commit-pulls request goes to
// it with, and when it went, then sends the request on its own copy of net/http's transport, where
// a send again keeps the context of the first send.
type sendDeadlines struct {
	base *http.Transport
	mu   sync.Mutex
	ends []attemptEnd
}

type attemptEnd struct {
	end     time.Time
	bounded bool
	at      time.Time
}

func (s *sendDeadlines) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/pulls") {
		end, bounded := r.Context().Deadline()
		s.mu.Lock()
		s.ends = append(s.ends, attemptEnd{end, bounded, time.Now()})
		s.mu.Unlock()
	}
	return s.base.RoundTrip(r)
}

// Each permit a commit-pulls request's attempt asks for, the one before the transport sends the
// request again included, is asked within a span of its own that ends under a minute after that
// ask, and GitHub's answer keeps the call's whole bound from the send: where the client bounds a
// call at two hours, the request goes to the transport on those two hours, which the permit's
// window ends only for a send that has not written its headers by then
// (githubapp.TestThePermitSpanEndsOnlyASendThatHasNotBegun), so a permit's minute and the one after
// it hold each of its sends (INFRA-3663).
func TestEachSendGoesUnderAMinuteAfterItsPermit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const warm = "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1"
	const sha = "f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2"
	var sends atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("sha") == sha && sends.Add(1) == 1 {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Errorf("take the connection of the first send: %v", err)
				return
			}
			_ = conn.Close()
			return
		}
		mustEncode(t, w, []any{})
	})
	transport := &sendDeadlines{base: http.DefaultTransport.(*http.Transport).Clone()}
	t.Cleanup(transport.base.CloseIdleConnections)
	client := fake.newTestClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}), githubapp.WithRequestTimeout(2*time.Hour))
	var mu sync.Mutex
	var asked []time.Time
	var permitEnds []attemptEnd
	permits := githubapp.WithRESTInstallationPermit(ctx, func(ctx context.Context, installation int64) error {
		end, bounded := ctx.Deadline()
		mu.Lock()
		asked = append(asked, time.Now())
		permitEnds = append(permitEnds, attemptEnd{end: end, bounded: bounded})
		mu.Unlock()
		_, taken, err := takeCommitPullPermit(ctx, pool, installation, false, time.Time{})
		if err != nil {
			return err
		}
		if !taken {
			return ErrCommitPullPaced
		}
		return nil
	})
	list := func(sha string) error {
		return client.ListCommitPullRequests(permits, "acme", "widgets", sha, 1, nil, func([]byte) error { return nil })
	}
	if err := list(warm); err != nil {
		t.Fatalf("read the commit whose answer leaves a kept-alive connection: %v", err)
	}
	mu.Lock()
	asked, permitEnds = nil, nil
	mu.Unlock()
	transport.mu.Lock()
	transport.ends = nil
	transport.mu.Unlock()
	if err := list(sha); err != nil {
		t.Fatalf("read the commit whose first send loses its connection: %v", err)
	}
	if sent := sends.Load(); sent != 2 {
		t.Fatalf("GitHub received the request %d times, want 2: the first send and the transport's send again", sent)
	}
	mu.Lock()
	defer mu.Unlock()
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(asked) != 2 || len(transport.ends) == 0 {
		t.Fatalf("the read asked for %d permits and gave the transport %d attempts, want 2 permits and an attempt", len(asked), len(transport.ends))
	}
	for index, end := range permitEnds {
		if within := asked[index].Add(time.Minute); !end.bounded || !end.end.Before(within) {
			t.Errorf("permit %d was asked for with an end at %s (bounded %v), want one before %s, a minute after it was asked for", index+1, end.end.Format(time.RFC3339Nano), end.bounded, within.Format(time.RFC3339Nano))
		}
	}
	for index, end := range transport.ends {
		if call := end.at.Add(2*time.Hour - time.Minute); !end.bounded || end.end.Before(call) {
			t.Errorf("attempt %d went to the transport at %s with an end at %s (bounded %v), want the call's two hours from then: none before %s", index+1, end.at.Format(time.RFC3339Nano), end.end.Format(time.RFC3339Nano), end.bounded, call.Format(time.RFC3339Nano))
		}
	}
}

// A request whose caller's context ends while its permit is asked for is not sent, and the read's
// attempt records no send: where the caller's context ends a second after the read begins and the
// permit is granted two seconds after it was asked for, GitHub receives nothing, and the attempt
// (githubreads.Attempt) reads as one that reached GitHub not at all, as the client checks the
// caller's end again once the permit is granted (INFRA-3663). An earlier read looked up the
// installation and minted its token, so the attempt holds the one charged request alone.
func TestARequestWhoseCallerEndsDuringItsPermitIsNotSent(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const warm = "f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5"
	const sha = "f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3"
	var sends atomic.Int32
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("sha") == sha {
			sends.Add(1)
		}
		mustEncode(t, w, []any{})
	})
	client := fake.newTestClient()
	if err := client.ListCommitPullRequests(ctx, "acme", "widgets", warm, 1, nil, func([]byte) error { return nil }); err != nil {
		t.Fatalf("read the commit that looks up the installation and mints its token: %v", err)
	}
	caller, end := context.WithTimeout(ctx, time.Second)
	defer end()
	begun, attempt := githubreads.Begin(caller, githubreads.DeliveryReconcile)
	permits := githubapp.WithRESTInstallationPermit(begun, func(ctx context.Context, installation int64) error {
		_, taken, err := takeCommitPullPermit(ctx, pool, installation, false, time.Time{})
		if err != nil {
			return err
		}
		if !taken {
			return ErrCommitPullPaced
		}
		time.Sleep(2 * time.Second)
		return nil
	})
	err := client.ListCommitPullRequests(permits, "acme", "widgets", sha, 1, nil, func([]byte) error { return nil })
	if sent := sends.Load(); sent != 0 {
		t.Fatalf("GitHub received %d sends of a request whose caller ended while its permit was asked for, want 0", sent)
	}
	if err == nil {
		t.Fatal("the read whose caller ended while its permit was asked for answered no error, want the caller's end")
	}
	if sent, _, _ := attempt.Outcome(); sent {
		t.Fatal("the attempt of the read whose caller ended while its permit was asked for records a send, want none: GitHub received nothing")
	}
}

// askAgainOnceEnded is a transport that, at each commit-pulls send it gets, ends the caller's
// context and then asks the request for its body again, as net/http does before it sends a
// request again. It keeps what each ask answered and sends no commit-pulls request to GitHub; the
// other requests go on its own copy of net/http's transport.
type askAgainOnceEnded struct {
	base   *http.Transport
	end    context.CancelFunc
	mu     sync.Mutex
	sends  int
	asked  []error
	noBody bool
}

func (a *askAgainOnceEnded) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(r.URL.Path, "/pulls") {
		return a.base.RoundTrip(r)
	}
	a.end()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sends++
	if r.GetBody == nil {
		a.noBody = true
	} else {
		body, err := r.GetBody()
		if body != nil {
			_ = body.Close()
		}
		a.asked = append(a.asked, err)
	}
	if r.Body != nil {
		_ = r.Body.Close()
	}
	return nil, errors.New("the test's transport sends no commit-pulls request")
}

// A permit is not asked for once the attempt's context has ended: where the caller's context ends
// after the first permit, and net/http then asks the request for its body again to send it again,
// the body answers the context's end and no second permit is asked for (INFRA-3663).
func TestASendAgainAfterTheCallersEndAsksNoPermit(t *testing.T) {
	t.Parallel()
	const sha = "f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4"
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	caller, end := context.WithCancel(t.Context())
	defer end()
	transport := &askAgainOnceEnded{base: http.DefaultTransport.(*http.Transport).Clone(), end: end}
	t.Cleanup(transport.base.CloseIdleConnections)
	client := fake.newTestClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}))
	var permits atomic.Int32
	ctx := githubapp.WithRESTInstallationPermit(caller, func(context.Context, int64) error {
		permits.Add(1)
		return nil
	})
	if err := client.ListCommitPullRequests(ctx, "acme", "widgets", sha, 1, nil, func([]byte) error { return nil }); err == nil {
		t.Fatal("the read whose caller ended answered no error, want one")
	}
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if transport.noBody || transport.sends == 0 {
		t.Fatalf("the commit-pulls request went to the transport %d times, with no GetBody %v; want a GetBody that asks its permit first", transport.sends, transport.noBody)
	}
	for index, err := range transport.asked {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("ask %d for the body again after the caller's end answered %v, want context.Canceled", index+1, err)
		}
	}
	if asked := permits.Load(); asked != 1 {
		t.Fatalf("the read asked for %d permits, want 1: none once the caller's context has ended", asked)
	}
}

// noPageWaits is a page clock whose waits end at once.
type noPageWaits struct{}

func (noPageWaits) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

// A page GitHub answers 502 each time gets githubPageAttempts tries in all, as from one read with no
// budget: where the budget holds three permits, the read's first try of page two takes the last, its
// other tries go past the budget, which counts each, and the merge refresh after it takes the read's
// answer and asks for the page no more (INFRA-3663).
func TestAPageRetriedPastTheBudgetGetsNoMoreTriesThanOneRead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedGadgetsIssue(t, ctx, pool, 1)
	const number = 65
	fake := newFakeGitHub(t)
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d", number), func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, headReadPullJSON(number, true))
	})
	var discovery, first, second atomic.Int32
	fake.handle("GET /repos/acme/gadgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		discovery.Add(1)
		mustEncode(t, w, []any{headReadPullJSON(number, true)})
	})
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("page") {
		case "1":
			first.Add(1)
			githubtest.LinkNextPage(w, r, 2)
			mustEncode(t, w, []any{headReadCommit(headReadFirst, "feat: the first page")})
		case "2":
			second.Add(1)
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, `{"message":"Bad Gateway"}`)
		default:
			githubtest.Unexpected(t, w, r)
		}
	})
	client := fake.newTestClient()
	knowCommitPullInstallation(t, client, gadgetsRepo)
	leaveCommitPullPermits(t, ctx, pool, 1, 3)
	messages := &CommitMessageReads{}
	attributor := NewAttributor()
	attributor.waits = noPageWaits{}
	pulls, err := attributor.ReadCommitPulls(ctx, pool, client, messages, gadgetsRepo, headReadX, time.Now())
	if err != nil || len(pulls.Heads) != 1 {
		t.Fatalf("the read whose page two GitHub answered 502 answered %d pull requests and %v, want #%d, attributed without its commit messages", len(pulls.Heads), err, number)
	}
	if pulls, one, two := discovery.Load(), first.Load(), second.Load(); pulls != 1 || one != 1 || two != githubPageAttempts {
		t.Fatalf("the read sent the commit's pull requests %d times, page one %d times and page two %d times, want 1, 1 and %d", pulls, one, two, githubPageAttempts)
	}
	if taken := commitPullPermitsTaken(t, ctx, pool); taken != CommitPullReadsPerHour-3+2+githubPageAttempts {
		t.Fatalf("the budget holds %d permits, want %d: one for each send", taken, CommitPullReadsPerHour-3+2+githubPageAttempts)
	}
	_ = attributor.RefreshPullRequestHead(ctx, pool, client, nil, messages, gadgetsRepo, number, time.Now())
	if two := second.Load(); two != githubPageAttempts {
		t.Errorf("GitHub received page two %d times after the refresh, want %d, as from one read", two, githubPageAttempts)
	}
	if one := first.Load(); one != 1 {
		t.Errorf("GitHub received page one %d times, want 1", one)
	}
}

// A read whose request for the commit's pull requests takes one of the budget's last two permits
// reads both pages of the pull request's commits, the second past the budget, and credits the pull
// request from them (INFRA-3663).
func TestAReadPastItsFirstPermitReadsEveryPageItNeeds(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	own := seedGadgetsIssue(t, ctx, pool, 1)
	const number = 66
	fake := newFakeGitHub(t)
	var discovery, first, second atomic.Int32
	fake.handle("GET /repos/acme/gadgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		discovery.Add(1)
		mustEncode(t, w, []any{headReadPullJSON(number, true)})
	})
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("page") {
		case "1":
			first.Add(1)
			githubtest.LinkNextPage(w, r, 2)
			mustEncode(t, w, []any{headReadCommit(headReadFirst, "feat: the work\n\nDispatch: "+own)})
		case "2":
			second.Add(1)
			mustEncode(t, w, []any{headReadCommit(headReadX, "feat: finish the work")})
		default:
			githubtest.Unexpected(t, w, r)
		}
	})
	client := fake.newTestClient()
	knowCommitPullInstallation(t, client, gadgetsRepo)
	leaveCommitPullPermits(t, ctx, pool, 1, 2)
	pulls, err := NewAttributor().ReadCommitPulls(ctx, pool, client, &CommitMessageReads{}, gadgetsRepo, headReadX, time.Now())
	if err != nil || len(pulls.Heads) != 1 {
		t.Fatalf("the read answered %d pull requests and %v, want #%d", len(pulls.Heads), err, number)
	}
	if got := creditedTo(pulls.Heads[0].IssueKey); got != own {
		t.Errorf("the read credits #%d to %q, want %s, which its page one names", number, got, own)
	}
	if pulls, one, two := discovery.Load(), first.Load(), second.Load(); pulls != 1 || one != 1 || two != 1 {
		t.Errorf("GitHub received the commit's pull requests %d times, page one %d times and page two %d times, want 1 each", pulls, one, two)
	}
	if taken := commitPullPermitsTaken(t, ctx, pool); taken != CommitPullReadsPerHour+1 {
		t.Errorf("the budget holds %d permits after three requests on its last two, want %d", taken, CommitPullReadsPerHour+1)
	}
}

// A commit-pulls read the budget refuses sends GitHub no request of any kind, takes no permit and
// answers nothing: the installation its client holds for the repository, from the client's earlier
// read, is asked before the read sends anything, a token mint included. Once the budget has room,
// the next read on that client sends what exact main's read on it sends: the commit's pull
// requests, as the client holds the installation and its token (INFRA-3663).
func TestACommitPullsReadIsRefusedOnlyBeforeItsFirstRequest(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const earlier = "f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8"
	const sha = "f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9"
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	var log requestLog
	attributor := NewAttributor()
	client := newAppClient(t, githubtest.Spec{Record: log.record, Handle: fake.mux.ServeHTTP})
	if _, err := attributor.ReadCommitPulls(ctx, pool, client, nil, "acme/widgets", earlier, time.Now()); err != nil {
		t.Fatalf("the client's earlier read: %v", err)
	}
	log.take()
	if _, err := pool.Exec(ctx, `delete from github_send_allowances`); err != nil {
		t.Fatal(err)
	}
	leaveCommitPullPermits(t, ctx, pool, 1, 0)
	pulls, err := attributor.ReadCommitPulls(ctx, pool, client, nil, "acme/widgets", sha, time.Now())
	if !errors.Is(err, ErrCommitPullPaced) || pulls.Heads != nil || pulls.AtHead || pulls.OtherBase {
		t.Fatalf("a read on a spent budget answered %+v and %v, want nothing and ErrCommitPullPaced", pulls, err)
	}
	if sent := log.take(); len(sent) != 0 {
		t.Fatalf("a read on a spent budget sent GitHub %d requests %q, want none", len(sent), sent)
	}
	if taken := commitPullPermitsTaken(t, ctx, pool); taken != CommitPullReadsPerHour {
		t.Fatalf("the budget holds %d permits after a refused read, want the %d before it", taken, CommitPullReadsPerHour)
	}
	if _, err := pool.Exec(ctx, `delete from github_send_allowances`); err != nil {
		t.Fatal(err)
	}
	if _, err := attributor.ReadCommitPulls(ctx, pool, client, nil, "acme/widgets", sha, time.Now()); err != nil {
		t.Fatalf("the read once the budget has room answered %v, want it sent", err)
	}
	want := []string{"GET /repos/acme/widgets/commits/" + sha + "/pulls"}
	if sent := log.take(); !slices.Equal(sent, want) {
		t.Fatalf("the read once the budget has room sent %q, want %q", sent, want)
	}
	if taken := commitPullPermitsTaken(t, ctx, pool); taken != 1 {
		t.Fatalf("the budget holds %d permits after the read's one request, want 1", taken)
	}
}

// A read that started on its fork's installation reads the parent's pull request on the parent's
// token, and the parent's budget counts each such request and refuses none, also past
// CommitPullReadsPerHour: a read asks only the budget of the installation its client holds for its
// own repository, and nothing is refused once a read has sent (INFRA-3663).
func TestAForkReadCountsItsParentsRequestsPastTheParentsBudget(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 7)
	const sha = "6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b"
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/upstream/widgets/installation", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"id": 2, "app_slug": "delivery-test", "permissions": fake.permissions})
	})
	serveForkOf(t, fake, forkRepo, parentRepo)
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{parentPullJSON(41, "Tidy the popup", "fix", sha, "open")})
	})
	var parentReads atomic.Int32
	fake.handle("GET /repos/upstream/widgets/pulls/41/commits", func(w http.ResponseWriter, _ *http.Request) {
		parentReads.Add(1)
		mustEncode(t, w, []any{map[string]any{"sha": sha, "commit": map[string]any{"message": "fix: the popup\n\nDispatch: " + issue}}})
	})
	if _, err := pool.Exec(ctx, `insert into github_send_allowances values ($1, date_trunc('minute', now()), $2)`, CommitPullShare(2).Key, CommitPullReadsPerHour); err != nil {
		t.Fatalf("spend the parent's commit-pulls budget: %v", err)
	}
	var sends installationSends
	client := newAppClient(t, githubtest.Spec{Record: sends.record, Handle: fake.mux.ServeHTTP})
	knowCommitPullInstallation(t, client, forkRepo)
	if _, err := NewAttributor().ReadCommitPulls(ctx, pool, client, nil, forkRepo, sha, time.Now()); errors.Is(err, ErrCommitPullPaced) {
		t.Fatalf("the read at the fork's commit was paced with the fork's budget unspent: %v", err)
	}
	if read := parentReads.Load(); read != 1 {
		t.Fatalf("GitHub received the parent's #41 commits %d times, want 1", read)
	}
	sent := sends.snapshot()[2]
	if charged := commitPullPermitsByInstallation(t, ctx, pool)[2]; charged != CommitPullReadsPerHour+sent {
		t.Fatalf("the parent's budget holds %d permits, want %d: its spent budget and one for each of the %d requests sent on its token", charged, CommitPullReadsPerHour+sent, sent)
	}
}

// A slow permit takes nothing from the time GitHub has to answer a send: where another process
// holds the installation's budget lock for 3 s while the read asks the permit of a pull request's
// commits, and GitHub answers that request 1.5 s after it comes, a client whose calls end 4 s after
// they begin reads the commits with one send, as exact main, which asks no permit, does
// (INFRA-3663).
func TestASlowPermitLeavesTheSendItsWholeCallBound(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	own := seedGadgetsIssue(t, ctx, pool, 1)
	const number = 68
	const held, bound, answer = 3 * time.Second, 4 * time.Second, 1500 * time.Millisecond
	locked, released := make(chan struct{}), make(chan error, 1)
	holdTheLock := func() error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			close(locked)
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		err = githubsend.Lock(ctx, tx, lockSendShares, CommitPullShare(1).Key)
		close(locked)
		if err != nil {
			return err
		}
		time.Sleep(held)
		return tx.Commit(ctx)
	}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/gadgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		go func() { released <- holdTheLock() }()
		<-locked
		mustEncode(t, w, []any{headReadPullJSON(number, true)})
	})
	var sends atomic.Int32
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, _ *http.Request) {
		sends.Add(1)
		time.Sleep(answer)
		mustEncode(t, w, []any{headReadCommit(headReadX, "feat: the work\n\nDispatch: "+own)})
	})
	client := fake.newTestClient(githubapp.WithRequestTimeout(bound))
	attributor := NewAttributor()
	attributor.waits = noPageWaits{}
	pulls, err := attributor.ReadCommitPulls(ctx, pool, client, &CommitMessageReads{}, gadgetsRepo, headReadX, time.Now())
	if err := <-released; err != nil {
		t.Fatalf("hold the budget's lock: %v", err)
	}
	if err != nil || len(pulls.Heads) != 1 || creditedTo(pulls.Heads[0].IssueKey) != own {
		t.Fatalf("the read answered %+v and %v, want #%d credited to %s", pulls.Heads, err, number, own)
	}
	if sent := sends.Load(); sent != 1 {
		t.Fatalf("GitHub received #%d's commits %d times, want 1: the permit's %s wait takes nothing from the call's %s", number, sent, held, bound)
	}
}

// The budget passes CommitPullReadsPerHour only by the later requests of the reads under way when it
// fills (CommitPullReadsPerHour): three reads whose first requests take its last three permits each
// read two pages of a pull request's commits past it, so it holds CommitPullReadsPerHour - 3 + 3 * 3,
// and a read that begins after sends nothing (INFRA-3663). GitHub answers no read's first request
// until all three are asked, so each takes its first permit before any reads on.
func TestReadsUnderWayWhenTheBudgetFillsPassItOnlyByTheirLaterRequests(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	own := seedGadgetsIssue(t, ctx, pool, 1)
	const number = 67
	const reads, sends = 3, 3
	shas := []string{
		"a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1",
		"a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2",
		"a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3",
	}
	const late = "a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4"
	fake := newFakeGitHub(t)
	var listed, lateAsked atomic.Int32
	allAsked := make(chan struct{})
	fake.handle("GET /repos/acme/gadgets/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("sha") == late {
			lateAsked.Add(1)
			mustEncode(t, w, []any{})
			return
		}
		if listed.Add(1) == reads {
			close(allAsked)
		}
		select {
		case <-allAsked:
		case <-time.After(30 * time.Second):
			t.Errorf("the other reads' first requests never came: the reads did not run side by side")
		case <-r.Context().Done():
			return
		}
		mustEncode(t, w, []any{headReadPullJSON(number, true)})
	})
	var commitPages atomic.Int32
	fake.handle(fmt.Sprintf("GET /repos/acme/gadgets/pulls/%d/commits", number), func(w http.ResponseWriter, r *http.Request) {
		commitPages.Add(1)
		switch r.URL.Query().Get("page") {
		case "1":
			githubtest.LinkNextPage(w, r, 2)
			mustEncode(t, w, []any{headReadCommit(headReadFirst, "feat: the work\n\nDispatch: "+own)})
		case "2":
			mustEncode(t, w, []any{headReadCommit(headReadX, "feat: finish the work")})
		default:
			githubtest.Unexpected(t, w, r)
		}
	})
	client := fake.newTestClient()
	knowCommitPullInstallation(t, client, gadgetsRepo)
	leaveCommitPullPermits(t, ctx, pool, 1, reads)
	answers := make([]CommitPulls, reads)
	errs := make([]error, reads)
	var group sync.WaitGroup
	for index, sha := range shas {
		group.Go(func() {
			answers[index], errs[index] = NewAttributor().ReadCommitPulls(ctx, pool, client, nil, gadgetsRepo, sha, time.Now())
		})
	}
	group.Wait()
	for index, sha := range shas {
		if errs[index] != nil || len(answers[index].Heads) != 1 || creditedTo(answers[index].Heads[0].IssueKey) != own {
			t.Errorf("the read at %s answered %+v and %v, want #%d credited to %s", sha, answers[index].Heads, errs[index], number, own)
		}
	}
	if pages := commitPages.Load(); pages != reads*(sends-1) {
		t.Errorf("GitHub received %d pages of #%d's commits, want %d: two for each read", pages, number, reads*(sends-1))
	}
	if taken := commitPullPermitsTaken(t, ctx, pool); taken != CommitPullReadsPerHour-reads+reads*sends {
		t.Fatalf("the budget holds %d permits, want %d: the %d before the reads, then %d sends of each",
			taken, CommitPullReadsPerHour-reads+reads*sends, CommitPullReadsPerHour-reads, sends)
	}
	if _, err := NewAttributor().ReadCommitPulls(ctx, pool, client, nil, gadgetsRepo, late, time.Now()); !errors.Is(err, ErrCommitPullPaced) {
		t.Fatalf("a read begun past the filled budget answered %v, want ErrCommitPullPaced", err)
	}
	if sent := lateAsked.Load(); sent != 0 {
		t.Fatalf("a read begun past the filled budget sent GitHub %d requests, want 0", sent)
	}
}

// requestLog keeps the method and path of each request the fake GitHub receives.
type requestLog struct {
	mu   sync.Mutex
	sent []string
}

func (l *requestLog) record(r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sent = append(l.sent, r.Method+" "+r.URL.Path)
}

// take answers the requests received since the last take.
func (l *requestLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	sent := l.sent
	l.sent = nil
	return sent
}

// A read is asked of the installation its client holds for the repository, the one the client's
// token for it is minted for, and of no other: a read whose client holds none sends what exact main
// sends, unasked, and counts each send on its token's installation. Installations 1 and 2 have
// spent their budgets, and acme/widgets is on 1. A cold client's first read is unasked: it sends
// the installation lookup, the token mint and the commit's pull requests, and counts that send on
// 1; its next read is asked of 1 and refused before it sends anything. GitHub then moves
// acme/widgets to installation 2, and the client, which still holds 1, asks 1 and sends on 1's
// token once 1 has room. With 1 spent again, a cold client's read sends on 2 unasked and counts
// there (INFRA-3663).
func TestAReadIsAskedOnlyOfTheInstallationItsClientHolds(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const first = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	const refused = "a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2"
	const held = "a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3"
	const cold = "a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4"
	var widgetsOn atomic.Int64
	widgetsOn.Store(1)
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/installation", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"id": widgetsOn.Load(), "app_slug": "delivery-test", "permissions": fake.permissions})
	})
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	var log requestLog
	var sends installationSends
	spec := githubtest.Spec{Record: func(r *http.Request) { log.record(r); sends.record(r) }, Handle: fake.mux.ServeHTTP}
	attributor := NewAttributor()
	read := func(client *githubapp.Client, sha string) ([]string, error) {
		t.Helper()
		log.take()
		_, err := attributor.ReadCommitPulls(ctx, pool, client, nil, "acme/widgets", sha, time.Now())
		return log.take(), err
	}
	spend := func(installation int64) {
		t.Helper()
		if _, err := pool.Exec(ctx, `delete from github_send_allowances where share = $1`, CommitPullShare(installation).Key); err != nil {
			t.Fatal(err)
		}
		leaveCommitPullPermits(t, ctx, pool, installation, 0)
	}
	permits := func() (int, int) {
		t.Helper()
		taken := commitPullPermitsByInstallation(t, ctx, pool)
		return taken[1], taken[2]
	}
	spend(1)
	spend(2)
	client := newAppClient(t, spec)
	sent, err := read(client, first)
	want := []string{"GET /repos/acme/widgets/installation", "POST /app/installations/1/access_tokens", "GET /repos/acme/widgets/commits/" + first + "/pulls"}
	if err != nil || !slices.Equal(sent, want) {
		t.Fatalf("a cold client's first read, with installation 1's budget spent, answered %v and sent %q, want %q, what exact main sends", err, sent, want)
	}
	if one, two := permits(); one != CommitPullReadsPerHour+1 || two != CommitPullReadsPerHour {
		t.Fatalf("installations 1 and 2 hold %d and %d permits after the cold read's one send on 1's token, want %d and %d", one, two, CommitPullReadsPerHour+1, CommitPullReadsPerHour)
	}
	if sent, err := read(client, refused); !errors.Is(err, ErrCommitPullPaced) || len(sent) != 0 {
		t.Fatalf("the client's next read, for which it holds installation 1, answered %v and sent %q, want ErrCommitPullPaced and nothing", err, sent)
	}
	widgetsOn.Store(2)
	if _, err := pool.Exec(ctx, `delete from github_send_allowances where share = $1`, CommitPullShare(1).Key); err != nil {
		t.Fatal(err)
	}
	before := sends.snapshot()
	sent, err = read(client, held)
	want = []string{"GET /repos/acme/widgets/commits/" + held + "/pulls"}
	if err != nil || !slices.Equal(sent, want) {
		t.Fatalf("the client's read once acme/widgets moved to installation 2, for which it still holds 1, answered %v and sent %q, want %q", err, sent, want)
	}
	if after := sends.snapshot(); after[1] != before[1]+1 || after[2] != before[2] {
		t.Fatalf("that read sent %v requests by installation, from %v, want one more on installation 1's token, the budget it asked", after, before)
	}
	if one, two := permits(); one != 1 || two != CommitPullReadsPerHour {
		t.Fatalf("installations 1 and 2 hold %d and %d permits, want 1, the permit 1's budget let the read start on and its one send went on, and %d", one, two, CommitPullReadsPerHour)
	}
	spend(1)
	sent, err = read(newAppClient(t, spec), cold)
	want = []string{"GET /repos/acme/widgets/installation", "POST /app/installations/2/access_tokens", "GET /repos/acme/widgets/commits/" + cold + "/pulls"}
	if err != nil || !slices.Equal(sent, want) {
		t.Fatalf("a cold client's read of acme/widgets, now on installation 2, with installations 1 and 2 spent, answered %v and sent %q, want %q, what exact main sends, unasked", err, sent, want)
	}
	if one, two := permits(); one != CommitPullReadsPerHour || two != CommitPullReadsPerHour+1 {
		t.Fatalf("installations 1 and 2 hold %d and %d permits, want %d and %d: the cold read's send counted on its token's installation, 2", one, two, CommitPullReadsPerHour, CommitPullReadsPerHour+1)
	}
}

// A read whose first request never goes gives back the permit it took before it sent anything:
// where its token mint fails, and where its caller leaves while the mint is under way, so the
// give-back does not end with the caller. A read whose first request went keeps its permit. Each
// read's client holds the repository's installation, from a token that expires too soon to be used
// again, so each read is asked and then mints (INFRA-3663).
func TestAReadWhoseFirstRequestNeverGoesGivesItsPermitBack(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const sha = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"
	var mint atomic.Value
	minting, released := make(chan struct{}, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	fake := newFakeGitHub(t)
	fake.handle("POST /app/installations/1/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		switch mint.Load() {
		case "fails":
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Internal Server Error"}`)
		case "hangs":
			minting <- struct{}{}
			select {
			case <-r.Context().Done():
			case <-released:
			}
		case "expiring":
			w.WriteHeader(http.StatusCreated)
			mustEncode(t, w, map[string]any{"token": "ghs_fake_1_expiring", "expires_at": time.Now().Add(time.Minute)})
		default:
			w.WriteHeader(http.StatusCreated)
			mustEncode(t, w, map[string]any{"token": "ghs_fake_1_settle", "expires_at": time.Now().Add(time.Hour)})
		}
	})
	fake.handle("GET /repos/acme/widgets/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})
	knowing := func(next string) *githubapp.Client {
		t.Helper()
		client := fake.newTestClient()
		mint.Store("expiring")
		knowCommitPullInstallation(t, client, "acme/widgets")
		mint.Store(next)
		return client
	}
	permits := func() int { return commitPullPermitsByInstallation(t, ctx, pool)[1] }
	if _, err := NewAttributor().ReadCommitPulls(ctx, pool, knowing("fails"), nil, "acme/widgets", sha, time.Now()); err == nil || errors.Is(err, ErrCommitPullPaced) {
		t.Fatalf("the read whose token mint failed answered %v, want the mint's error", err)
	}
	if taken := permits(); taken != 0 {
		t.Fatalf("installation 1 holds %d permits after a read whose token mint failed, want 0: the read's permit given back", taken)
	}
	left, leave := context.WithCancel(ctx)
	defer leave()
	client := knowing("hangs")
	// Registered after the client's fake GitHub, so it runs before that server's Close, which waits
	// for the hung mint's handler to return.
	t.Cleanup(release)
	answered := make(chan error, 1)
	go func() {
		_, err := NewAttributor().ReadCommitPulls(left, pool, client, nil, "acme/widgets", sha, time.Now())
		answered <- err
	}()
	testwait.Receive(t, "the read's token mint", minting)
	leave()
	if err := testwait.Receive(t, "the answer of the read whose caller left", answered); err == nil {
		t.Fatal("the read whose caller left during its token mint answered no error")
	}
	release()
	if taken := permits(); taken != 0 {
		t.Fatalf("installation 1 holds %d permits after a read whose caller left during its token mint, want 0: the read's permit given back", taken)
	}
	if _, err := NewAttributor().ReadCommitPulls(ctx, pool, knowing("mints"), nil, "acme/widgets", sha, time.Now()); err != nil {
		t.Fatalf("the read whose token mint answered: %v", err)
	}
	if taken := permits(); taken != 1 {
		t.Fatalf("installation 1 holds %d permits after a read that sent its one request, want 1: the permit that request used", taken)
	}
}

// A read's first send whose token names no installation the client knows keeps the permit the read
// took before it sent anything, the only permit the budget can count that send on, so no send goes
// with no permit counted. No client of a test can send such a token, which only a minted token the
// client forgot carries, so the read's pacing is asked as the client would ask it (INFRA-3663).
func TestAFirstSendWhoseTokenNamesNoInstallationKeepsTheReadsPermit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	pacing, err := startCommitPulls(ctx, pool, 7)
	if err != nil {
		t.Fatalf("start the read: %v", err)
	}
	if err := pacing.permit(ctx, 0); err != nil {
		t.Fatalf("the first send's permit answered %v, want it sent", err)
	}
	pacing.settle(ctx)
	if taken := commitPullPermitsByInstallation(t, ctx, pool)[7]; taken != 1 {
		t.Fatalf("installation 7 holds %d permits after a read whose one send's token named no installation, want 1: the read's permit, which that send went on", taken)
	}
}

func TestARequestRefusedAConnectionGivesItsUnusedPermitBack(t *testing.T) {
	t.Parallel()
	waits := connwait.Bounds{First: 200 * time.Millisecond, Later: 400 * time.Millisecond}
	database := storetest.Open(t)
	pool := storetest.WithConnectionWaits(t, database, waits).Pool
	accesslog.HandlerFunc("/results", func(_ http.ResponseWriter, r *http.Request) {
		pacing, err := startCommitPulls(r.Context(), pool, 7)
		if err != nil {
			t.Errorf("start the read: %v", err)
			return
		}
		release := storetest.HoldConnections(t, pool, 0)
		_, err = pool.Exec(r.Context(), "select 1")
		if _, refused := connwait.Refused(err); !refused {
			t.Errorf("the read's next statement ended with %v, want its wait for a connection refused", err)
		}
		time.AfterFunc(waits.Later*3/2, release)
		pacing.settle(r.Context())
	}, nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/results", nil))
	if taken := commitPullPermitsByInstallation(t, t.Context(), database.Pool)[7]; taken != 0 {
		t.Fatalf("installation 7 holds %d permits after a read that was refused a connection before it sent anything, want 0", taken)
	}
}

// A read's first send that asks past commitPullPrepaidSpan moves the permit the read took before it
// sent anything to the minute its own count is in, in the count's transaction, so no moment holds
// two permits for that send and a read the budget's margin would let start is not refused
// meanwhile: where the read's permit was taken two minutes before its first send asks, the budget
// then holds that send's one permit, in a minute after the take's (INFRA-3663).
func TestAFirstSendPastItsPrepaidSpanMovesTheReadsPermitToItsMinute(t *testing.T) {
	t.Parallel()
	moveCommitPullPermitLate(t, 7)
}

// A read's first send whose token names no installation, asked past commitPullPrepaidSpan, moves
// the read's permit the same way, on the read's installation, the only one the budget can count
// that send on, so that send too begins under a minute after the take that counts it read the
// database's clock (INFRA-3663).
func TestALateFirstSendWhoseTokenNamesNoInstallationMovesTheReadsPermitToItsMinute(t *testing.T) {
	t.Parallel()
	moveCommitPullPermitLate(t, 0)
}

// moveCommitPullPermitLate starts a read on installation 7, places its permit two minutes earlier,
// has the read's first send ask with a token of installation token, and checks that installation 7
// then holds one permit, in a minute after the take's, and held one at each commit that wrote its
// budget, so a count and a give-back in two transactions would show both permits at the count's.
func moveCommitPullPermitLate(t *testing.T, token int64) {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	pacing, err := startCommitPulls(ctx, pool, 7)
	if err != nil {
		t.Fatalf("start the read: %v", err)
	}
	if _, err := pool.Exec(ctx, `update github_send_allowances set minute = minute - interval '2 minutes' where share = $1`, CommitPullShare(7).Key); err != nil {
		t.Fatalf("place the read's permit two minutes earlier: %v", err)
	}
	pacing.paidAt, pacing.paidIn = pacing.paidAt.Add(-2*time.Minute), pacing.paidIn.Add(-2*time.Minute)
	commits := watchCommitPullCommits(t, ctx, pool)
	held := func(when string) {
		t.Helper()
		rows, err := pool.Query(ctx, `select minute, used from github_send_allowances where share = $1`, CommitPullShare(7).Key)
		if err != nil {
			t.Fatalf("read installation 7's budget: %v", err)
		}
		defer rows.Close()
		minutes := map[time.Time]int{}
		for rows.Next() {
			var minute time.Time
			var used int
			if err := rows.Scan(&minute, &used); err != nil {
				t.Fatalf("read installation 7's budget: %v", err)
			}
			minutes[minute] = used
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read installation 7's budget: %v", err)
		}
		if len(minutes) != 1 {
			t.Fatalf("installation 7 holds permits in minutes %v %s, want one permit, in one minute after the read's take at %s", minutes, when, pacing.paidIn)
		}
		for minute, used := range minutes {
			if used != 1 || !minute.After(pacing.paidIn) {
				t.Fatalf("installation 7 holds %d permits in %s %s, want one, in a minute after the read's take at %s", used, minute, when, pacing.paidIn)
			}
		}
	}
	if err := pacing.permit(ctx, token); err != nil {
		t.Fatalf("the first send's permit answered %v, want it sent", err)
	}
	held("once the read's first send, asked past commitPullPrepaidSpan, was counted")
	pacing.settle(ctx)
	held("once the read ended")
	if atCommits := commits(); len(atCommits) == 0 || slices.ContainsFunc(atCommits, func(at []int64) bool { return at[0] != 1 || at[1] != 0 }) {
		t.Fatalf("installation 7 held %v permits as the transactions that wrote its budget committed, want 1 at each of at least one: the move's count and give-back in one transaction", atCommits)
	}
}

// watchCommitPullCommits has a deferred trigger record the permits installations 7 and 8 hold as
// each transaction that writes either budget commits, the states another transaction can read,
// and answers those records in commit order, each the permits of 7 and of 8.
func watchCommitPullCommits(t *testing.T, ctx context.Context, pool *store.Pool) func() [][]int64 {
	t.Helper()
	for _, statement := range []string{
		`create table commit_pull_read_commits (
			seq bigint generated always as identity, seven bigint not null, eight bigint not null)`,
		`create function commit_pull_read_commit() returns trigger language plpgsql as $$
		begin
			insert into commit_pull_read_commits (seven, eight)
			select coalesce(sum(used) filter (where share = 'commit-pulls:7'), 0),
				coalesce(sum(used) filter (where share = 'commit-pulls:8'), 0)
			from github_send_allowances;
			return null;
		end $$`,
		`create constraint trigger commit_pull_read_commit after insert or update or delete on github_send_allowances
			deferrable initially deferred for each row execute function commit_pull_read_commit()`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("watch the budgets of installations 7 and 8 at each commit: %v", err)
		}
	}
	return func() [][]int64 {
		t.Helper()
		var held [][]int64
		if err := pool.QueryRow(ctx, `
			select coalesce(array_agg(array[seven, eight] order by seq), '{}') from commit_pull_read_commits
		`).Scan(&held); err != nil {
			t.Fatalf("read the budgets of installations 7 and 8 at each commit: %v", err)
		}
		return held
	}
}

// A read's first send with another installation's token, as where the client's entry for the
// repository changed during the read, gives the read's own permit back before it is counted on
// that installation, so the read never holds a permit of each: at no commit that writes either
// budget do installations 7 and 8 both hold a permit, and once the send is counted 8 holds its one
// permit and 7 none. A count first, with the read's permit given back after it or at the read's
// end, leaves a commit at which both hold one (INFRA-3663).
func TestAFirstSendOnAnotherInstallationsTokenGivesTheReadsPermitBackBeforeItsCount(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	pacing, err := startCommitPulls(ctx, pool, 7)
	if err != nil {
		t.Fatalf("start the read: %v", err)
	}
	commits := watchCommitPullCommits(t, ctx, pool)
	check := func(when string) {
		t.Helper()
		held := commits()
		if len(held) == 0 || slices.ContainsFunc(held, func(at []int64) bool { return at[0] > 0 && at[1] > 0 }) {
			t.Fatalf("installations 7 and 8 held %v permits as the transactions that wrote their budgets committed %s, want at no commit a permit of each: the read's permit given back before the send's count", held, when)
		}
		if taken := commitPullPermitsByInstallation(t, ctx, pool); taken[7] != 0 || taken[8] != 1 {
			t.Fatalf("installations 7 and 8 hold %d and %d permits %s, want 0 and 1: the read's permit given back and that send's counted", taken[7], taken[8], when)
		}
	}
	if err := pacing.permit(ctx, 8); err != nil {
		t.Fatalf("the first send's permit answered %v, want it sent", err)
	}
	check("once the read's first send went on 8's token")
	pacing.settle(ctx)
	check("once the read ended")
}

// A later send of a read under way whose count cannot be written before its ask ends is still sent,
// uncounted: with another transaction holding the installation's budget lock, the send's permit
// answers nil once the ask's end cuts the count, and the budget holds only the first send's permit
// (INFRA-3663).
func TestALaterSendWhoseCountCannotBeWrittenIsSentUncounted(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	pacing, err := startCommitPulls(ctx, pool, 7)
	if err != nil {
		t.Fatalf("start the read: %v", err)
	}
	if err := pacing.permit(ctx, 7); err != nil {
		t.Fatalf("the first send's permit answered %v, want it sent", err)
	}
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if err := githubsend.Lock(ctx, holder, lockSendShares, CommitPullShare(7).Key); err != nil {
		t.Fatalf("hold installation 7's budget lock: %v", err)
	}
	asking, asked := context.WithTimeout(ctx, 500*time.Millisecond)
	defer asked()
	if err := pacing.permit(asking, 7); err != nil {
		t.Fatalf("the later send's permit, whose count waited on the lock past its ask's end, answered %v, want the send to go", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if taken := commitPullPermitsByInstallation(t, ctx, pool)[7]; taken != 1 {
		t.Fatalf("installation 7 holds %d permits, want 1: the first send's, with the later send uncounted", taken)
	}
}
