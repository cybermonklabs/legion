package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const pushFixture = "../../../scripts/fixtures/github/push.json"

type recordedPush struct {
	repo, branch string
}

type recordedReach struct {
	installationID int64
	account, repo  string
}

// recordingPushes stands for the architecture importer: it records each push the intake hands it
// (Pushed), each import the intake starts for one (the start Pushed answers), and each source a
// grant reaches (MarkGranted), whose mark fails with markError when that is set.
type recordingPushes struct {
	mu        sync.Mutex
	pushes    []recordedPush
	started   []recordedPush
	reaches   []recordedReach
	attempts  int
	markError error
}

func (r *recordingPushes) Pushed(_ context.Context, _ pgx.Tx, repo, branch string) (func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	push := recordedPush{repo: repo, branch: branch}
	r.pushes = append(r.pushes, push)
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.started = append(r.started, push)
	}, nil
}

func (r *recordingPushes) MarkGranted(_ context.Context, _ pgx.Tx, installationID int64, account string, repositories []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempts++
	if r.markError != nil {
		return r.markError
	}
	if repositories == nil {
		repositories = []string{""}
	}
	for _, repo := range repositories {
		r.reaches = append(r.reaches, recordedReach{installationID: installationID, account: account, repo: repo})
	}
	return nil
}

func (r *recordingPushes) recorded() []recordedPush {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.pushes)
}

func (r *recordingPushes) imports() []recordedPush {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.started)
}

func (r *recordingPushes) markAttempts() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.attempts
}

func (r *recordingPushes) recordedReaches() []recordedReach {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.reaches)
}

type failingPushes struct {
	recordingPushes
	failures atomic.Int32
}

func (f *failingPushes) Pushed(ctx context.Context, tx pgx.Tx, repo, branch string) (func(), error) {
	start, _ := f.recordingPushes.Pushed(ctx, tx, repo, branch)
	if f.failures.Add(-1) >= 0 {
		return nil, errors.New("read the architecture sources: the test refuses it")
	}
	return start, nil
}

func pushEnvelope(t *testing.T, owner, name, ref string) contracts.Envelope {
	t.Helper()
	envelope, _ := pushEnvelopeOf(t, owner, name, ref, nil)
	return envelope
}

func pushEnvelopeOf(t *testing.T, owner, name, ref string, edit func(body map[string]any)) (contracts.Envelope, contracts.GithubEnvelopeInput) {
	t.Helper()
	raw, err := os.ReadFile(pushFixture)
	if err != nil {
		t.Fatalf("read the push fixture: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode the push fixture: %v", err)
	}
	body["ref"] = ref
	body["repository"] = map[string]any{
		"name": name, "full_name": owner + "/" + name, "owner": map[string]any{"login": owner},
	}
	if edit != nil {
		edit(body)
	}
	delivery := testID(t)
	input := contracts.GithubEnvelopeInput{Event: "push", Delivery: delivery, Body: body, EventID: "event-" + delivery, TraceID: "trace-" + delivery}
	items := contracts.GithubEnvelopes(input, "@legion")
	if len(items) != 1 {
		t.Fatalf("a push of %s to %s/%s makes %d envelopes, want 1", ref, owner, name, len(items))
	}
	if err := items[0].Validate(); err != nil {
		t.Fatalf("the envelope of a push of %s to %s/%s: %v", ref, owner, name, err)
	}
	return items[0], input
}

func windowTestPush(before, after, forced string, pushedAt time.Time) func(map[string]any) {
	return func(body map[string]any) {
		body["before"], body["after"] = before, after
		delete(body, contracts.GithubPushForcedField)
		if forced != "" {
			body[contracts.GithubPushForcedField] = forced == "true"
		}
		if !pushedAt.IsZero() {
			body["repository"].(map[string]any)["pushed_at"] = float64(pushedAt.Unix())
		}
	}
}

func TestTheIntakeHandsABranchPushToItsImporter(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	natsClient := intakeTestClient(t)
	seedDeliverySettings(t, ctx, pool)
	settings := loadedSettingsCache(t, ctx, pool)
	if settings.Load() == nil {
		t.Fatal("the intake's settings cache holds no settings in a database where a row is saved")
	}
	fake := newFakeGitHub(t)
	pushes := &recordingPushes{}
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), settings, NewAttributor())
	intake.pushes = pushes
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)

	branch := pushEnvelope(t, "cybermonklabs", "legion", "refs/heads/release/1.2")
	if want := "notifications.github.cybermonklabs.legion.push.branch.release/1_2"; branch.Topic != want {
		t.Fatalf("the push of release/1.2 publishes on %s, want %s", branch.Topic, want)
	}
	if err := natsClient.Publish(branch); err != nil {
		t.Fatalf("publish %s: %v", branch.Topic, err)
	}
	awaitAcknowledged(t, natsClient)
	want := []recordedPush{{repo: "cybermonklabs/legion", branch: "release/1.2"}}
	if got := pushes.recorded(); !slices.Equal(got, want) {
		t.Fatalf("the importer was handed %+v for a push of refs/heads/release/1.2, want %+v: once, with the branch its ref names",
			got, want)
	}

	tag := pushEnvelope(t, "cybermonklabs", "legion", "refs/tags/v1.2.0")
	if want := "notifications.github.cybermonklabs.legion.push.tag.v1_2_0"; tag.Topic != want {
		t.Fatalf("the push of tag v1.2.0 publishes on %s, want %s", tag.Topic, want)
	}
	if err := natsClient.Publish(tag); err != nil {
		t.Fatalf("publish %s: %v", tag.Topic, err)
	}
	awaitAcknowledged(t, natsClient)
	if got := pushes.recorded(); !slices.Equal(got, want) {
		t.Fatalf("the importer was handed %+v once a push of a tag followed, want %+v: a tag starts no import", got, want)
	}

	stamped, err := GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if stamped.LastEventAt != nil {
		t.Fatalf("last_event_at = %v after a push of a branch and one of a tag, want null: a push is no delivery fact", *stamped.LastEventAt)
	}

	publishWorkflowEnvelope(t, natsClient, "acme", "gadgets", ".github/workflows/deploy.yml", 1)
	waitFor(t, func() bool {
		stamped, err = GetSettings(ctx, pool)
		return err == nil && stamped.LastEventAt != nil
	}, func() string {
		return fmt.Sprintf("last_event_at is still null after a workflow run of acme/gadgets, want its stamp: the check of the pushes above saw no row the intake writes (read: %v)", err)
	})
	if mints := fake.tokenMints.Load(); mints != 0 {
		t.Fatalf("minted %d installation tokens, want none: no envelope of this test is one the intake reads GitHub for", mints)
	}
}

func TestAPushTheImporterCouldNotTakeIsHandedBackAndTakenAtItsRedelivery(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	redeliverHeadWritesSoon(t)
	ackWaitPastTheRun(t)
	natsClient := intakeTestClient(t)
	pushes := &failingPushes{}
	pushes.failures.Store(1)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.pushes = pushes
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)

	branch := pushEnvelope(t, "acme", "widgets", "refs/heads/main")
	if err := natsClient.Publish(branch); err != nil {
		t.Fatalf("publish %s: %v", branch.Topic, err)
	}
	waitFor(t, func() bool { return len(pushes.recorded()) >= 2 }, func() string {
		return fmt.Sprintf("the importer was handed %+v, want the push twice: once refused, and again at the redelivery the hand-back asked for", pushes.recorded())
	})
	awaitAcknowledged(t, natsClient)
	want := []recordedPush{{repo: "acme/widgets", branch: "main"}, {repo: "acme/widgets", branch: "main"}}
	if got := pushes.recorded(); !slices.Equal(got, want) {
		t.Fatalf("the importer was handed %+v, want %+v: the refused push and its redelivery, and nothing after the redelivery's hand-over succeeded", got, want)
	}
}

// A delivery of a push that the intake handed to the importer is not handed over again when the
// same delivery comes back, as a replay of the stream from an older position brings it, and a
// push of another delivery still is.
//
// Fails where the intake hands a push over without reading whether its delivery was applied before
// (eventApply.push without its effectPushHandOff check).
func TestAPushDeliveryThatComesBackIsNotHandedToTheImporterAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	logs := captureIntakeLogs(t)
	pushes := &recordingPushes{}
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), pushes: pushes, heldDurable: heldDurable{tuning: tuningFor(t)}}
	first := pushEnvelope(t, "acme", "widgets", "refs/heads/main")
	for range 2 {
		if _, failures := in.route(ctx, nil, &first); failures != nil {
			t.Fatalf("route the push of delivery %s: %v", first.SourceEventID, joined(failures))
		}
	}
	other := pushEnvelope(t, "acme", "widgets", "refs/heads/main")
	if _, failures := in.route(ctx, nil, &other); failures != nil {
		t.Fatalf("route the push of delivery %s: %v", other.SourceEventID, joined(failures))
	}
	want := []recordedPush{{repo: "acme/widgets", branch: "main"}, {repo: "acme/widgets", branch: "main"}}
	if got := pushes.recorded(); !slices.Equal(got, want) {
		t.Fatalf("the importer was handed %+v, want %+v: delivery %s once though it came twice, and delivery %s once",
			got, want, first.SourceEventID, other.SourceEventID)
	}
	var applied []map[string]any
	for _, record := range logs() {
		if record["msg"] == "dispatch delivery: a push's delivery was applied before" {
			applied = append(applied, record)
		}
	}
	if len(applied) != 1 || applied[0]["level"] != "INFO" || applied[0]["delivery_guid"] != first.SourceEventID || applied[0]["repo"] != "acme/widgets" {
		t.Fatalf("logged %v, want one INFO line naming delivery %s and acme/widgets", applied, first.SourceEventID)
	}
}

// A push whose hand-off to the importer failed is handed over again at its redelivery, and once
// that hand-off has succeeded, a later delivery of it is not.
//
// Fails where the intake records the push's delivery as applied before the importer took it: its
// redelivery is then never handed over, and no import starts for the push.
func TestAPushWhoseHandOffFailedIsHandedOverAtItsRedeliveryAndThenNoMore(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	pushes := &failingPushes{}
	pushes.failures.Store(1)
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), pushes: pushes, heldDurable: heldDurable{tuning: tuningFor(t)}}
	envelope := pushEnvelope(t, "acme", "widgets", "refs/heads/main")
	if _, failures := in.route(ctx, nil, &envelope); !errors.Is(joined(failures), errPushNotHandedOver) {
		t.Fatalf("the refused hand-off answered %v, want %v", joined(failures), errPushNotHandedOver)
	}
	for delivery := range 2 {
		if _, failures := in.route(ctx, nil, &envelope); failures != nil {
			t.Fatalf("route redelivery %d of the push: %v", delivery+1, joined(failures))
		}
	}
	want := []recordedPush{{repo: "acme/widgets", branch: "main"}, {repo: "acme/widgets", branch: "main"}}
	if got := pushes.recorded(); !slices.Equal(got, want) {
		t.Fatalf("the importer was handed %+v, want %+v: the refused hand-off and its redelivery's, and nothing for the delivery after the redelivery's hand-off succeeded",
			got, want)
	}
}

// A base force push the intake cannot apply within its delivery bound is parked as owed, and the
// next repair pass applies it from that record before it asks GitHub anything: a pass whose queue
// read or comparison of the moved base GitHub fails still drops the branch's file lists and
// leaves nothing owed, while it fails and keeps the stored base, so the next pass asks again.
//
// Fails where the pass applies the owed force push only after its GitHub reads: a failed
// comparison or queue read leaves the force push owed and no record of it. The row whose force flag
// is "unknown" fails where the window takes that value as a flag (windowPushMovesBase reading the
// field as it is): the push then moves no base, and nothing is parked.
func TestTheIntakeRetriesABaseForcePushWithinItsDeliveryBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, branch, forced string
		blocked, uncertain   bool
		comparison           string
		oldBaseHeld          bool
		queueRefused         bool
	}{
		{name: "first_try", branch: "main", forced: "true"},
		{name: "past_the_cap", branch: "main", forced: "true", blocked: true},
		{name: "past_the_cap_on_another_branch", branch: "release", forced: "true", blocked: true},
		{name: "past_the_cap_without_a_force_flag", branch: "release", blocked: true, uncertain: true},
		{name: "past_the_cap_with_a_force_flag_neither_true_nor_false", branch: "release", forced: "unknown", blocked: true, uncertain: true},
		{name: "past_the_cap_and_a_comparison_GitHub_fails", branch: "main", forced: "true", blocked: true, comparison: "refused"},
		{name: "past_the_cap_and_a_new_base_GitHub_does_not_compare_yet", branch: "main", forced: "true", blocked: true, comparison: "gone", oldBaseHeld: true},
		{name: "past_the_cap_and_a_queue_read_GitHub_fails", branch: "main", forced: "true", blocked: true, queueRefused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake, _ := windowRepairTestRig(t)
			pool, ctx := r.pool, t.Context()
			fake.mu.Lock()
			fake.pulls = []map[string]any{windowTestPull(9, row.branch)}
			fake.mu.Unlock()
			seedWindowHead(t, ctx, pool, "acme/widgets", 9, row.branch)
			if _, err := pool.Exec(ctx, `
				insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
				values ('acme/widgets', 9, 'head-9', $1, '{a.go}', '', clock_timestamp() - interval '1 hour')`, row.branch); err != nil {
				t.Fatal(err)
			}
			if row.blocked {
				if _, err := pool.Exec(ctx, `alter table merge_window_base_force_pushes add constraint blocked check (base_ref <> '`+row.branch+`')`); err != nil {
					t.Fatal(err)
				}
			}
			redeliverHeadWritesSoon(t)
			ackWaitPastTheRun(t)
			capHeadWriteDeliveriesAt(t, 2)
			natsClient := intakeTestClient(t)
			pushes := &recordingPushes{}
			intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(),
				loadedSettingsCache(t, ctx, pool), NewAttributor())
			intake.pushes = pushes
			intake.windowRepos = []string{"acme/widgets"}
			startIntake(t, intake)
			awaitBoundDurable(t, natsClient)

			after := "after"
			if row.branch != "main" {
				after = "release-after"
			}
			if err := natsClient.Publish(windowTestPushEnvelope(t, row.branch, "base", after, row.forced)); err != nil {
				t.Fatal(err)
			}
			if err := natsClient.Publish(pushEnvelope(t, "acme", "widgets", "refs/heads/ordinary")); err != nil {
				t.Fatal(err)
			}
			waitFor(t, func() bool { return len(pushes.recorded()) >= 2 }, func() string {
				return fmt.Sprintf("pushes = %+v; want the force push and the ordinary push handed over", pushes.recorded())
			})
			awaitAcknowledged(t, natsClient)
			counts := map[string]int{}
			for _, p := range pushes.recorded() {
				counts[p.branch]++
			}
			if counts[row.branch] != 1 || counts["ordinary"] != 1 {
				t.Fatalf("push handoffs = %v; want the force push handed over once, at its first delivery, however often the window's write had it delivered, and one ordinary push", counts)
			}
			state := func() (sha string, marked, owed, gaps int, kept, current bool) {
				t.Helper()
				if err := pool.QueryRow(ctx, `
					select followed_commit,
						(select count(*) from merge_window_base_force_pushes where repo = 'acme/widgets' and base_ref = $1),
						(select count(*) from merge_window_base_moves_owed where repo = 'acme/widgets'),
						(select count(*) from merge_window_event_gaps where repo = 'acme/widgets'),
						exists (select from pull_request_window_files where repo = 'acme/widgets' and number = 9),
						exists (select from merge_window_current_file_lists where repo = 'acme/widgets' and number = 9)
					from merge_window_repositories where repo = 'acme/widgets'`, row.branch).Scan(&sha, &marked, &owed, &gaps, &kept, &current); err != nil {
					t.Fatal(err)
				}
				return sha, marked, owed, gaps, kept, current
			}
			wantBase := "base"
			if row.branch == "main" {
				wantBase = "after"
			}
			if !row.blocked {
				if sha, marked, _, _, kept, current := state(); sha != wantBase || marked != 1 || !kept || current {
					t.Fatalf("after the force push's first delivery: base = %q, force-push records = %d, #9's list kept = %t, current = %t; want %q, one, and #9's list kept but read again", sha, marked, kept, current, wantBase)
				}
				return
			}
			if sha, marked, owed, gaps, kept, current := state(); sha != "base" || marked != 0 || owed != 1 || gaps != 1 || !kept || current {
				t.Fatalf("after the cap parked the force push: base = %q, force-push records = %d, owed base moves = %d, gaps = %d, #9's list kept = %t, current = %t; want the base unmoved, no record, %s owed, one gap and #9's list kept but not current while its branch owes the move", sha, marked, owed, gaps, kept, current, row.branch)
			}
			if _, err := pool.Exec(ctx, `alter table merge_window_base_force_pushes drop constraint blocked`); err != nil {
				t.Fatal(err)
			}
			var heldAsked []string
			if row.oldBaseHeld {
				// The shared fake answers GET /repos/{owner}/{repo}/commits/{sha}; record which commits were asked.
				fake.mu.Lock()
				fake.recordRequest = func(req *http.Request) {
					if sha, ok := strings.CutPrefix(req.URL.Path, "/repos/acme/widgets/commits/"); ok && req.Method == http.MethodGet && !strings.Contains(sha, "/") {
						fake.mu.Lock()
						heldAsked = append(heldAsked, sha)
						fake.mu.Unlock()
					}
				}
				fake.mu.Unlock()
			}
			failing := row.comparison != "" || row.queueRefused
			var atQueue string
			fake.mu.Lock()
			fake.base, fake.comparison, fake.queueRefused = wantBase, row.comparison, row.queueRefused
			if failing {
				fake.beforeQueue = sync.OnceFunc(func() {
					var marked, owed int
					err := pool.QueryRow(ctx, `select
						(select count(*) from merge_window_base_force_pushes where repo = 'acme/widgets' and base_ref = 'main'),
						(select count(*) from merge_window_base_moves_owed where repo = 'acme/widgets')`).Scan(&marked, &owed)
					fake.mu.Lock()
					atQueue = fmt.Sprintf("force-push records = %d, owed base moves = %d, error %v", marked, owed, err)
					fake.mu.Unlock()
				})
			}
			fake.mu.Unlock()
			if failing {
				stage := "base moves"
				if row.queueRefused {
					stage = "queue"
				}
				err := r.Repair(ctx)
				if want := "merge window acme/widgets: " + stage + ": "; err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("the repair pass whose GitHub read fails: %v, want a failure naming %q", err, want)
				}
				fake.mu.Lock()
				queued, held := atQueue, slices.Clone(heldAsked)
				fake.comparison, fake.queueRefused = "", false
				fake.mu.Unlock()
				if want := "force-push records = 1, owed base moves = 0, error <nil>"; queued != want {
					t.Fatalf("when the failing pass read the queue: %q; want %q: the owed force push is applied before the pass asks GitHub anything", queued, want)
				}
				if row.oldBaseHeld && !slices.Equal(held, []string{"base"}) {
					t.Fatalf("GitHub was asked whether it holds %q, want [base]: the stored base", held)
				}
				if sha, marked, owed, _, kept, current := state(); sha != "base" || marked != 1 || owed != 0 || !kept || current {
					t.Fatalf("after the repair pass whose GitHub read fails: base = %q, force-push records = %d, owed base moves = %d, #9's list kept = %t, current = %t; want the base unmoved, the parked force push's record, none owed, and #9's list kept but read again", sha, marked, owed, kept, current)
				}
			}
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the repair pass after the park: %v", err)
			}
			if sha, marked, owed, _, kept, current := state(); sha != wantBase || marked != 1 || owed != 0 || !kept || current {
				t.Fatalf("after the repair pass whose GitHub reads succeed: base = %q, force-push records = %d, owed base moves = %d, #9's list kept = %t, current = %t; want %q, the force push's record, which the repair writes, none owed, and #9's list kept but read again", sha, marked, owed, kept, current, wantBase)
			}
			var uncertain bool
			if err := pool.QueryRow(ctx, `select uncertain from merge_window_base_force_pushes where repo = 'acme/widgets' and base_ref = $1`,
				row.branch).Scan(&uncertain); err != nil {
				t.Fatal(err)
			}
			if uncertain != row.uncertain {
				t.Errorf("the repair pass recorded the parked push of %s with force flag %q as uncertain %t, want %t: only a push that names no force flag is a move the window cannot judge",
					row.branch, row.forced, uncertain, row.uncertain)
			}
		})
	}
}

func windowTestPushEnvelope(t *testing.T, branch, before, after, forced string) contracts.Envelope {
	t.Helper()
	if forced == "" || forced == "true" || forced == "false" {
		envelope, _ := pushEnvelopeOf(t, "acme", "widgets", "refs/heads/"+branch, windowTestPush(before, after, forced, time.Time{}))
		return envelope
	}
	envelope, _ := pushEnvelopeOf(t, "acme", "widgets", "refs/heads/"+branch, windowTestPush(before, after, "", time.Time{}))
	var payload map[string]string
	if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
		t.Fatal(err)
	}
	payload[contracts.GithubPushForcedField] = forced
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	envelope.Payload = string(raw)
	return envelope
}

// A repair pass whose read of the queue finds the base moved writes no record of a lost base move
// where a push event applied the move while the queue was read: the confirmed record of a forced
// push stays confirmed, and an ordinary push leaves no record.
//
// Fails where the repair writes its record on the base it read before the query
// (markWindowLostBaseMove without its check under the base lock).
func TestARepairWritesNoLostBaseMoveOverAPushAppliedDuringItsRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, forced  string
		wantRecords   int
		wantUncertain bool
	}{
		{name: "confirmed_force_push", forced: "true", wantRecords: 1},
		{name: "ordinary_push", forced: "false", wantRecords: 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake, in := windowRepairTestRig(t)
			ctx := t.Context()
			routed := false
			fake.mu.Lock()
			fake.base, fake.comparison = "after", "diverged"
			fake.beforeQueue = func() {
				if routed {
					return
				}
				routed = true
				envelope := windowTestPushEnvelope(t, "main", "base", "after", row.forced)
				if _, err := in.route(ctx, nil, &envelope); err != nil {
					t.Errorf("route the push while the queue is read: %v", err)
				}
			}
			fake.mu.Unlock()
			if err := r.Repair(ctx); err != nil {
				t.Fatalf("the repair pass: %v", err)
			}
			var sha string
			var records int
			var uncertain bool
			if err := r.pool.QueryRow(ctx, `
				select followed_commit,
					(select count(*) from merge_window_base_force_pushes where repo = 'acme/widgets' and base_ref = 'main'),
					coalesce((select uncertain from merge_window_base_force_pushes where repo = 'acme/widgets' and base_ref = 'main'), false)
				from merge_window_repositories where repo = 'acme/widgets'`).Scan(&sha, &records, &uncertain); err != nil {
				t.Fatal(err)
			}
			if !routed || sha != "after" || records != row.wantRecords || uncertain != row.wantUncertain {
				t.Fatalf("routed %t; base = %q, force-push records = %d, uncertain = %t; want the push routed, 'after', %d record(s) and uncertain %t",
					routed, sha, records, uncertain, row.wantRecords, row.wantUncertain)
			}
		})
	}
}

// A force push the intake parks while a repair pass reads the queue is applied by that pass, though
// the default branch did not move: the pass applies owed base moves again after its GitHub reads,
// as well as before them. #9's list on release stops being current in that pass, and nothing is
// owed after it.
//
// Fails where the pass applies owed base moves only before its GitHub reads: the release force
// push stays owed, with no record, and #9's list stays current until the next pass.
func TestARepairAppliesAForcePushParkedDuringItsRead(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	seedWindowHead(t, ctx, r.pool, "acme/widgets", 9, "release")
	if _, err := r.pool.Exec(ctx, `
		insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
		values ('acme/widgets', 9, 'head-9', 'release', '{a.go}', '', clock_timestamp() - interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	state := func() (sha string, marked, owed int, current bool) {
		t.Helper()
		if err := r.pool.QueryRow(ctx, `
			select followed_commit,
				(select count(*) from merge_window_base_force_pushes where repo = 'acme/widgets' and base_ref = 'release'),
				(select count(*) from merge_window_base_moves_owed where repo = 'acme/widgets'),
				exists (select from merge_window_current_file_lists where repo = 'acme/widgets' and number = 9)
			from merge_window_repositories where repo = 'acme/widgets'`).Scan(&sha, &marked, &owed, &current); err != nil {
			t.Fatal(err)
		}
		return sha, marked, owed, current
	}
	if _, marked, owed, current := state(); marked != 0 || owed != 0 || !current {
		t.Fatalf("control: before the pass, release force-push records = %d, owed base moves = %d, #9's list current = %t; want none, none and current", marked, owed, current)
	}
	parked := false
	fake.mu.Lock()
	fake.pulls = append(fake.pulls, windowTestPull(9, "release"))
	fake.beforeQueue = func() {
		if parked {
			return
		}
		parked = true
		move := &windowBaseMoveOwed{ref: "release", err: errWindowNotRecorded}
		if _, err := parkWindowEvent(ctx, r.pool, "acme/widgets", 0, windowRepairNotApplied, move, move); err != nil {
			t.Errorf("park the release force push while the queue is read: %v", err)
		}
	}
	fake.mu.Unlock()
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass: %v", err)
	}
	if sha, marked, owed, current := state(); !parked || sha != "base" || marked != 1 || owed != 0 || current {
		t.Fatalf("parked %t; base = %q, release force-push records = %d, owed base moves = %d, #9's list current = %t; want the push parked, the base unmoved, one record, none owed and #9's list read again",
			parked, sha, marked, owed, current)
	}
}

// A parked force push whose record cannot be written does not keep a repair pass from reading the
// queue: the pass reads it, as it did before it applied owed moves ahead of its GitHub reads, and
// fails where it applies them again after those reads, so the move stays owed. The next pass, with
// the record writable, applies it.
//
// Fails where a failure to apply owed moves before the GitHub reads ends the pass: GitHub is asked
// for no queue.
func TestAForcePushThatCannotBeRecordedLeavesTheRepairReadingTheQueue(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	move := &windowBaseMoveOwed{ref: "release", err: errWindowNotRecorded}
	if _, err := parkWindowEvent(ctx, r.pool, "acme/widgets", 0, windowRepairNotApplied, move, move); err != nil {
		t.Fatalf("park the release force push: %v", err)
	}
	if _, err := r.pool.Exec(ctx, `alter table merge_window_base_force_pushes add constraint blocked check (base_ref <> 'release')`); err != nil {
		t.Fatal(err)
	}
	state := func() (marked, owed int) {
		t.Helper()
		if err := r.pool.QueryRow(ctx, `select
			(select count(*) from merge_window_base_force_pushes where repo = 'acme/widgets' and base_ref = 'release'),
			(select count(*) from merge_window_base_moves_owed where repo = 'acme/widgets')`).Scan(&marked, &owed); err != nil {
			t.Fatal(err)
		}
		return marked, owed
	}
	fake.mu.Lock()
	before := fake.queueReads
	fake.mu.Unlock()
	err := r.Repair(ctx)
	if want := "merge window acme/widgets: base moves: "; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("the pass with the force push's record refused: %v, want a failure naming %q", err, want)
	}
	fake.mu.Lock()
	read := fake.queueReads - before
	fake.mu.Unlock()
	if marked, owed := state(); read != 1 || marked != 0 || owed != 1 {
		t.Fatalf("the pass with the force push's record refused read the queue %d times and left %d records and %d owed; want once, none and one", read, marked, owed)
	}
	if _, err := r.pool.Exec(ctx, `alter table merge_window_base_force_pushes drop constraint blocked`); err != nil {
		t.Fatal(err)
	}
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the pass with the record writable: %v", err)
	}
	if marked, owed := state(); marked != 1 || owed != 0 {
		t.Fatalf("after the pass with the record writable: %d records and %d owed; want one and none", marked, owed)
	}
}

// A pass applies the force push owed to each of its repositories before it reads GitHub for any of
// them, and again at each repository's turn before that repository's reads. So a pass whose time
// ends during the first repository's queue read still drops the file list on the second
// repository's force-pushed branch, though it never starts that repository's read; and a force
// push parked for the second repository while the pass reads the first is applied at the second
// one's turn, though GitHub fails that repository's queue read.
//
// The first row fails where a pass applies a repository's owed force push only at that
// repository's turn: at acme/widgets' queue read, the pass's first GitHub read, acme/other's force
// push is still owed with no record, and the pass ends before acme/other's turn. The second row
// fails where the attempt at the repository's turn is gone and only the attempt at the pass's
// start is left. While the push is owed, #7's list is not current.
func TestAPassAppliesEachRepositorysOwedForcePushBeforeItReadsGitHub(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		parkedDuring bool
		want         string
		before       int
	}{
		{name: "owed_before_a_pass_whose_time_ends_at_the_first_repository", want: "merge window acme/other: not started: ", before: 1},
		{name: "parked_during_the_first_repository_and_the_second_queue_read_GitHub_fails", parkedDuring: true, want: "merge window acme/other: queue: "},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, "acme/widgets", "acme/other")
			onInstallationTwo(t, r, fake)
			ctx := t.Context()
			if _, err := r.pool.Exec(ctx, `
				insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
				values ('acme/other', 7, 'head-7', 'main', '{a.go}', '', clock_timestamp() - interval '1 hour')`); err != nil {
				t.Fatal(err)
			}
			park := func() error {
				move := &windowBaseMoveOwed{ref: "main", err: errWindowNotRecorded}
				_, err := parkWindowEvent(ctx, r.pool, "acme/other", 0, windowRepairNotApplied, move, move)
				return err
			}
			snapshot := func() string { return otherForcePush(ctx, r) }
			const applied = "acme/other's force-push records = 1, owed base moves = 0, #7's list current = false, error <nil>"
			if !row.parkedDuring {
				if err := park(); err != nil {
					t.Fatalf("park acme/other's force push: %v", err)
				}
			}
			if got, want := snapshot(), fmt.Sprintf("acme/other's force-push records = 0, owed base moves = %d, #7's list current = %t, error <nil>", row.before, row.before == 0); got != want {
				t.Fatalf("control: before the pass, %q; want %q", got, want)
			}
			clock := r.clock.(*clocktest.Fake)
			var parked, otherRead atomic.Bool
			var atFirstRead string
			fake.mu.Lock()
			fake.beforeQueueOf = func(ctx context.Context, repo string) {
				switch {
				case repo == "acme/widgets" && row.parkedDuring:
					if err := park(); err != nil {
						t.Errorf("park acme/other's force push while acme/widgets' queue is read: %v", err)
					}
					parked.Store(true)
				case repo == "acme/widgets":
					first := snapshot()
					fake.mu.Lock()
					atFirstRead = first
					fake.mu.Unlock()
					clock.Advance(windowPassTimeout)
					<-ctx.Done()
				case repo == "acme/other":
					otherRead.Store(true)
					fake.mu.Lock()
					fake.queueRefused = true
					fake.mu.Unlock()
				}
			}
			fake.mu.Unlock()
			err := r.Pass(ctx)
			if err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("the pass = %v; want a failure naming %q", err, row.want)
			}
			fake.mu.Lock()
			first := atFirstRead
			fake.mu.Unlock()
			if !row.parkedDuring && first != applied {
				t.Fatalf("at acme/widgets' queue read, the pass's first GitHub read: %q; want %q: the owed force push is applied before the pass asks GitHub anything", first, applied)
			}
			if row.parkedDuring && (!parked.Load() || !otherRead.Load()) {
				t.Fatalf("parked during acme/widgets' queue read %t, acme/other's queue read reached GitHub %t; want both", parked.Load(), otherRead.Load())
			}
			if got := snapshot(); got != applied {
				t.Fatalf("after the pass: %q; want %q: one record, none owed and #7's list read again", got, applied)
			}
		})
	}
}

// A refresh applies the force push owed to each of its repositories before it reads GitHub, as a
// pass does, so a force push parked between passes drops the branch's file lists at the next wake
// rather than at the next pass, and a queue read that GitHub fails does not keep it owed.
//
// Fails where only a pass applies owed force pushes: at the refresh's first GitHub query the force
// push is still owed with no record, and it stays owed after the refresh. While it is owed, #9's
// list on release is not current.
func TestARefreshAppliesAnOwedForcePushBeforeItReadsGitHub(t *testing.T) {
	t.Parallel()
	r, fake, _ := windowRepairTestRig(t)
	ctx := t.Context()
	seedWindowHead(t, ctx, r.pool, "acme/widgets", 9, "release")
	if _, err := r.pool.Exec(ctx, `
		insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
		values ('acme/widgets', 9, 'head-9', 'release', '{a.go}', '', clock_timestamp() - interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	move := &windowBaseMoveOwed{ref: "release", err: errWindowNotRecorded}
	if _, err := parkWindowEvent(ctx, r.pool, "acme/widgets", 0, windowRepairNotApplied, move, move); err != nil {
		t.Fatalf("park the release force push: %v", err)
	}
	if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"},
		`{"kind":"pr","action":"enqueued","repo":"acme/widgets","number":"7","head_sha":"head-7","base_ref":"main","draft":"false"}`); err != nil {
		t.Fatalf("record #7's queue move: %v", err)
	}
	if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha) values ('acme/widgets', 7, 'head-7')
		on conflict (repo, number) do update set head_sha = excluded.head_sha`); err != nil {
		t.Fatal(err)
	}
	state := func() (marked, owed int, current bool, err error) {
		err = r.pool.QueryRow(ctx, `select
			(select count(*) from merge_window_base_force_pushes where repo = 'acme/widgets' and base_ref = 'release'),
			(select count(*) from merge_window_base_moves_owed where repo = 'acme/widgets'),
			exists (select from merge_window_current_file_lists where repo = 'acme/widgets' and number = 9)`).Scan(&marked, &owed, &current)
		return marked, owed, current, err
	}
	if marked, owed, current, err := state(); err != nil || marked != 0 || owed != 1 || current {
		t.Fatalf("control: before the refresh, release force-push records = %d, owed base moves = %d, #9's list current = %t, error %v; want none, one and not current while it is owed", marked, owed, current, err)
	}
	var atQuery string
	snapshot := func(into *string) func() {
		return sync.OnceFunc(func() {
			marked, owed, current, err := state()
			fake.mu.Lock()
			*into = fmt.Sprintf("force-push records = %d, owed base moves = %d, #9's list current = %t, error %v", marked, owed, current, err)
			fake.mu.Unlock()
		})
	}
	fake.mu.Lock()
	fake.queueRefused = true
	fake.beforeQuery = snapshot(&atQuery)
	fake.mu.Unlock()
	err := r.Refresh(ctx)
	if want := "merge window queue acme/widgets: "; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("the refresh whose queue read GitHub fails: %v, want a failure naming %q", err, want)
	}
	fake.mu.Lock()
	queried := atQuery
	fake.mu.Unlock()
	const applied = "force-push records = 1, owed base moves = 0, #9's list current = false, error <nil>"
	if queried != applied {
		t.Fatalf("at the refresh's first GitHub query: %q; want %q: the owed force push is applied before the refresh asks GitHub anything", queried, applied)
	}
	if marked, owed, current, err := state(); err != nil || marked != 1 || owed != 0 || current {
		t.Fatalf("after the refresh: release force-push records = %d, owed base moves = %d, #9's list current = %t, error %v; want one record, none owed and #9's list read again", marked, owed, current, err)
	}
}

func otherForcePush(ctx context.Context, r *WindowReconcile) string {
	var marked, owed int
	var current bool
	err := r.pool.QueryRow(ctx, `select
		(select count(*) from merge_window_base_force_pushes where repo = 'acme/other' and base_ref = 'main'),
		(select count(*) from merge_window_base_moves_owed where repo = 'acme/other'),
		exists (select from merge_window_current_file_lists where repo = 'acme/other' and number = 7)`).Scan(&marked, &owed, &current)
	return fmt.Sprintf("acme/other's force-push records = %d, owed base moves = %d, #7's list current = %t, error %v", marked, owed, current, err)
}

// A pass or a refresh waits a bounded time for the base lock of a repository that owes a force
// push, so a session that holds that lock for the whole run keeps no other repository from its
// GitHub reads: acme/widgets' queue is read while acme/other's lock is held, acme/other's force
// push stays owed, and the next run, with the lock free, applies it.
//
// Fails where the attempt at the start of a pass or a refresh waits for the lock with no limit of
// its own: acme/widgets' queue is not read while the lock is held.
func TestABaseLockHeldOnOneRepositoryKeepsNoOtherFromItsQueueRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(*WindowReconcile, context.Context) error
	}{
		{name: "pass", run: (*WindowReconcile).Pass},
		{name: "refresh", run: (*WindowReconcile).Refresh},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, "acme/widgets", "acme/other")
			onInstallationTwo(t, r, fake)
			ctx := t.Context()
			if _, err := r.pool.Exec(ctx, `
				insert into pull_request_window_files (repo, number, head_sha, base_ref, files, unread, read_at)
				values ('acme/other', 7, 'head-7', 'main', '{a.go}', '', clock_timestamp() - interval '1 hour')`); err != nil {
				t.Fatal(err)
			}
			move := &windowBaseMoveOwed{ref: "main", err: errWindowNotRecorded}
			if _, err := parkWindowEvent(ctx, r.pool, "acme/other", 0, windowRepairNotApplied, move, move); err != nil {
				t.Fatalf("park acme/other's force push: %v", err)
			}
			if _, err := RecordWindowEnvelope(ctx, r.pool, []string{"acme/widgets"},
				`{"kind":"pr","action":"enqueued","repo":"acme/widgets","number":"7","head_sha":"head-7","base_ref":"main","draft":"false"}`); err != nil {
				t.Fatalf("record acme/widgets#7's queue move: %v", err)
			}
			const owed = "acme/other's force-push records = 0, owed base moves = 1, #7's list current = false, error <nil>"
			if got := otherForcePush(ctx, r); got != owed {
				t.Fatalf("control: before the %s, %q; want %q", row.name, got, owed)
			}
			holder, err := r.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			if _, err := holder.Exec(ctx, `set local idle_in_transaction_session_timeout = 0`); err != nil {
				t.Fatal(err)
			}
			if err := lockWindowBase(ctx, holder, "acme/other"); err != nil {
				t.Fatalf("hold acme/other's base lock: %v", err)
			}
			read := make(chan string, 1)
			fake.mu.Lock()
			fake.beforeQueueOf = func(_ context.Context, repo string) {
				if repo != "acme/widgets" {
					return
				}
				select {
				case read <- otherForcePush(ctx, r):
				default:
				}
			}
			fake.mu.Unlock()
			held, cancel := context.WithCancel(ctx)
			defer cancel()
			ran := make(chan error, 1)
			go func() { ran <- row.run(r, held) }()
			atRead := testwait.Receive(t, "acme/widgets' queue read while another session holds acme/other's base lock", read)
			cancel()
			testwait.Receive(t, "the "+row.name+" to return once cancelled", ran)
			if atRead != owed {
				t.Fatalf("at acme/widgets' queue read: %q; want %q: acme/other's lock is held, so its force push stays owed", atRead, owed)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release acme/other's base lock: %v", err)
			}
			err = row.run(r, ctx)
			if got, want := otherForcePush(ctx, r), "acme/other's force-push records = 1, owed base moves = 0, #7's list current = false, error <nil>"; got != want {
				t.Fatalf("after a %s with acme/other's lock free (%v): %q; want %q", row.name, err, got, want)
			}
		})
	}
}

// A repository's owed force pushes are recorded one branch at a time, so a branch whose record
// cannot be written keeps no other branch owed: hotfix and stable are recorded and owe nothing,
// release stays owed, and the attempt fails naming release.
//
// Fails where a repository's owed branches are recorded in one transaction: release's failure rolls
// back hotfix's record, and stable is never tried.
func TestAForcePushThatCannotBeRecordedKeepsNoOtherBranchOwed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	parkOwedBranches(t, ctx, pool)
	if _, err := pool.Exec(ctx, `alter table merge_window_base_force_pushes add constraint blocked check (base_ref <> 'release')`); err != nil {
		t.Fatal(err)
	}
	err := markWindowOwedBaseMoves(ctx, pool, "acme/widgets")
	if want := "release: "; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("the attempt with release's record refused = %v; want a failure naming %q", err, want)
	}
	if got, want := owedBranches(t, ctx, pool), "hotfix: recorded true, owed false; release: recorded false, owed true; stable: recorded true, owed false"; got != want {
		t.Fatalf("after the attempt: %q; want %q", got, want)
	}
}

func owedBranches(t *testing.T, ctx context.Context, pool *store.Pool) string {
	t.Helper()
	var got string
	if err := pool.QueryRow(ctx, `
		select string_agg(format('%s: recorded %s, owed %s', b.ref,
			(exists (select from merge_window_base_force_pushes p where p.repo = 'acme/widgets' and p.base_ref = b.ref))::text,
			(exists (select from merge_window_base_moves_owed o where o.repo = 'acme/widgets' and o.base_ref = b.ref))::text), '; ' order by b.ref)
		from unnest(array['hotfix', 'release', 'stable']) as b(ref)`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

func parkOwedBranches(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	for _, ref := range []string{"hotfix", "release", "stable"} {
		move := &windowBaseMoveOwed{ref: ref, err: errWindowNotRecorded}
		if _, err := parkWindowEvent(ctx, pool, "acme/widgets", 0, windowRepairNotApplied, move, move); err != nil {
			t.Fatalf("park the %s force push: %v", ref, err)
		}
	}
}

// An owed row that another session holds, as the intake's park does while it owes release a newer
// force push, keeps back only its own branch, and only past the lock limit: a park that commits
// within the limit is waited for, and a hold past it fails the attempt naming release while hotfix
// and stable are recorded.
//
// Fails where an attempt locks every owed row before it records any: a hold past the limit keeps
// hotfix and stable owed too. Fails where it skips a held row: a brief hold still leaves release
// owed.
func TestAnOwedRowAnotherSessionHoldsKeepsBackOnlyItsOwnBranch(t *testing.T) {
	t.Parallel()
	for _, hold := range []string{"within the limit", "past the limit"} {
		t.Run(hold, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			parkOwedBranches(t, ctx, pool)
			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(ctx)
			var pid int64
			if err := holder.QueryRow(ctx, `select pg_backend_pid() from set_config('idle_in_transaction_session_timeout', '0', true)`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			if _, err := holder.Exec(ctx, `
				insert into merge_window_base_moves_owed (repo, base_ref, owed_at) values ('acme/widgets', 'release', clock_timestamp())
				on conflict (repo, base_ref) do update set owed_at = excluded.owed_at`); err != nil {
				t.Fatalf("hold release's owed row: %v", err)
			}
			ran := make(chan error, 1)
			go func() { ran <- markWindowOwedBaseMoves(ctx, pool, "acme/widgets") }()
			if hold == "within the limit" {
				waited := testwait.Until(t, "the attempt to wait for release's owed row or to return", func() (bool, bool) {
					var waiting bool
					if err := pool.QueryRow(ctx, `select exists (select from pg_stat_activity
						where datname = current_database() and wait_event_type = 'Lock' and $1::int = any(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
						t.Fatal(err)
					}
					return waiting, waiting || len(ran) > 0
				})
				if err := holder.Commit(ctx); err != nil {
					t.Fatalf("free release's owed row: %v", err)
				}
				err = testwait.Receive(t, "the attempt to return", ran)
				if got, want := owedBranches(t, ctx, pool), "hotfix: recorded true, owed false; release: recorded true, owed false; stable: recorded true, owed false"; !waited || err != nil || got != want {
					t.Fatalf("after an attempt while release's owed row is held within the limit (waited %t, %v): %q; want %q", waited, err, got, want)
				}
				return
			}
			err = testwait.Receive(t, "the attempt to return", ran)
			if got, want := owedBranches(t, ctx, pool), "hotfix: recorded true, owed false; release: recorded false, owed true; stable: recorded true, owed false"; got != want ||
				err == nil || !strings.Contains(err.Error(), "release: ") || !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
				t.Fatalf("after an attempt while release's owed row is held past the limit (%v): %q; want %q and a failure naming release with a lock timeout (SQLSTATE %s)",
					err, got, want, pgerrcode.LockNotAvailable)
			}
		})
	}
}

// An attempt whose commit fails names the commit's failure and each branch that failed before it,
// so the log says why each branch stays owed: release's and stable's records are refused, then the
// commit is refused, and the error names all three.
//
// Fails where a failed commit's error is returned alone: the branches' failures are lost.
func TestAnAttemptWhoseCommitFailsNamesEachBranchThatFailed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	parkOwedBranches(t, ctx, pool)
	if _, err := pool.Exec(ctx, `alter table merge_window_base_force_pushes add constraint blocked check (base_ref not in ('release', 'stable'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		create function test_owed_commit_refused() returns trigger language plpgsql as $$
		begin raise exception 'the commit of the owed force pushes is refused'; end $$;
		create constraint trigger test_owed_commit_refused after insert or update on merge_window_base_force_pushes
			deferrable initially deferred for each row execute function test_owed_commit_refused();
	`); err != nil {
		t.Fatal(err)
	}
	err := markWindowOwedBaseMoves(ctx, pool, "acme/widgets")
	for _, want := range []string{"release: ", "stable: ", "the commit of the owed force pushes is refused"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("the attempt whose commit is refused after release's and stable's records are refused = %v; want a failure naming %q", err, want)
		}
	}
	if got, want := owedBranches(t, ctx, pool), "hotfix: recorded false, owed true; release: recorded false, owed true; stable: recorded false, owed true"; got != want {
		t.Fatalf("after the refused commit: %q; want %q", got, want)
	}
}

// A pass whose base comparison finds a lost base move of a repository whose base lock another
// session holds goes on to the next repository: acme/other's record of the move gives up, its read
// fails at the base moves and keeps the stored tip, acme/widgets' queue is read, and the next pass,
// with the lock free, compares again and records the move.
//
// Fails where the record of a lost base move waits for the base lock with no limit of its own:
// acme/widgets' queue is not read while acme/other's lock is held.
func TestAPassGoesOnPastALostBaseMoveWhoseBaseLockIsHeld(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, "acme/other", "acme/widgets")
	onInstallationTwo(t, r, fake)
	ctx := t.Context()
	if _, err := r.pool.Exec(ctx, storetest.WindowSeed(`
		insert into merge_window_repositories (repo, followed_branch, followed_commit, required_checks, read_at)
		values ('acme/other', 'main', 'before', '{}', now())`)); err != nil {
		t.Fatal(err)
	}
	moved := func() string {
		var base string
		var marked int
		err := r.pool.QueryRow(ctx, `select
			(select followed_commit from merge_window_repositories where repo = 'acme/other'),
			(select count(*) from merge_window_base_force_pushes where repo = 'acme/other' and base_ref = 'main')`).Scan(&base, &marked)
		return fmt.Sprintf("acme/other's stored base = %s, force-push records = %d, error %v", base, marked, err)
	}
	holder, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `set local idle_in_transaction_session_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	if err := lockWindowBase(ctx, holder, "acme/other"); err != nil {
		t.Fatalf("hold acme/other's base lock: %v", err)
	}
	read := make(chan string, 1)
	fake.mu.Lock()
	fake.base, fake.comparison = "after", "diverged"
	fake.beforeQueueOf = func(_ context.Context, repo string) {
		if repo != "acme/widgets" {
			return
		}
		select {
		case read <- moved():
		default:
		}
	}
	fake.mu.Unlock()
	held, cancel := context.WithCancel(ctx)
	defer cancel()
	ran := make(chan error, 1)
	go func() { ran <- r.Pass(held) }()
	atRead := testwait.Receive(t, "acme/widgets' queue read while another session holds acme/other's base lock", read)
	err = testwait.Receive(t, "the pass to return", ran)
	if want := "acme/other's stored base = before, force-push records = 0, error <nil>"; atRead != want {
		t.Fatalf("at acme/widgets' queue read: %q; want %q: acme/other's lock is held, so its read keeps the stored tip and records nothing", atRead, want)
	}
	if want := "merge window acme/other: base moves: "; err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "SQLSTATE "+pgerrcode.LockNotAvailable) {
		t.Fatalf("the pass while acme/other's base lock is held: %v; want a failure naming %q with a lock timeout (SQLSTATE %s)", err, want, pgerrcode.LockNotAvailable)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("free acme/other's base lock: %v", err)
	}
	err = r.Pass(ctx)
	if got, want := moved(), "acme/other's stored base = after, force-push records = 1, error <nil>"; err != nil || got != want {
		t.Fatalf("after a pass with acme/other's base lock free (%v): %q; want no failure and %q", err, got, want)
	}
}
