package delivery

import (
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	firstEventNumber     = 70001
	eventDeliveryLimit   = 3
	deliveriesOfAnOutage = 3 * eventDeliveryLimit
)

type eventRig struct {
	pool      *store.Pool
	failing   *failingCalls
	client    *envoybustest.Client
	reconcile *Reconcile
	outcomes  *EventOutcomes
	logs      func() []map[string]any
}

func createEventTables(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `create table pushed_branches_test (repo text, branch text, primary key (repo, branch))`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/widgets', 'main', 'base', '{}', now())`); err != nil {
		t.Fatal(err)
	}
}

func startEventRig(t *testing.T) *eventRig {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	createEventTables(t, pool)

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{})
	})

	rig := &eventRig{pool: pool, failing: &failingCalls{}, client: intakeTestClient(t), outcomes: NewEventOutcomes(metrics.New()), logs: captureIntakeLogs(t)}
	tuning := tuningFor(t)
	tuning.headWriteRedeliverAfter, tuning.headWriteMaxDeliveries = 20*time.Millisecond, eventDeliveryLimit
	traced := storetest.Traced(t, pool, rig.failing, nil)
	intake := newIntake(tuning, rig.client, traced, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.windowRepos, intake.cancels = []string{deliveryRepo}, cancelTestEntries
	intake.pushes, intake.windowCI = branchPushes{}, recordsOfOneSuccess()
	intake.outcomes = rig.outcomes
	startIntake(t, intake)
	awaitBoundDurable(t, rig.client)
	rig.reconcile = NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).
		ImportPushes(branchPushes{}).CountOutcomes(rig.outcomes)
	return rig
}

func eventGUID(number int) string { return fmt.Sprintf("event-of-%d", number) }

func (r *eventRig) deliver(t *testing.T, event eventCase, number int) {
	t.Helper()
	event.seed(t, r.pool, number)
	r.publish(t, event, number)
}

func (r *eventRig) publish(t *testing.T, event eventCase, number int) {
	t.Helper()
	if err := r.client.Publish(*event.envelope(t, eventGUID(number), number)); err != nil {
		t.Fatalf("publish the event of #%d: %v", number, err)
	}
}

func (r *eventRig) factsWhereNothingFails(t *testing.T, event eventCase, number int) map[string][]string {
	t.Helper()
	event.seed(t, r.pool, number)
	before := databaseFacts(t, r.pool, number)
	r.publish(t, event, number)
	awaitAcknowledged(t, r.client)
	facts := databaseFacts(t, r.pool, number)
	if factsApart(facts, before) == "" {
		t.Fatalf("the event changed nothing in the database, which holds %v", before)
	}
	return facts
}

func (r *eventRig) kept(t *testing.T, number int) []string {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select coalesce(last_error, '') from delivery_owed_envelopes where delivery_guid = $1`, eventGUID(number))
	if err != nil {
		t.Fatalf("read the kept event of #%d: %v", number, err)
	}
	kept, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the kept event of #%d: %v", number, err)
	}
	return kept
}

// TestAnEventSurvivesAFailureAtTheFirstOfEachSixDatabaseCalls fails the first, seventh, thirteenth and
// each later sixth call of an event's handling, once each, at a delivery of its own, and finds
// the database as where nothing fails. This test and the five after it split the calls of one
// handling six ways: each failed call repeats the whole handling up to it, on a new connection that
// plans each trigger again, so one test over every call of a long handling took most of its shard's
// deadline.
//
// Fails where a handling whose database call failed once leaves the database apart from one where
// nothing fails, or where the handling makes no database call.
func TestAnEventSurvivesAFailureAtTheFirstOfEachSixDatabaseCalls(t *testing.T) {
	t.Parallel()
	survivesEachDatabaseFailureFrom(t, 1)
}

// TestAnEventSurvivesAFailureAtTheSecondOfEachSixDatabaseCalls fails the second call of an
// event's handling and each sixth one after it.
//
// Fails where such a failed call leaves the database apart from a handling where nothing fails.
func TestAnEventSurvivesAFailureAtTheSecondOfEachSixDatabaseCalls(t *testing.T) {
	t.Parallel()
	survivesEachDatabaseFailureFrom(t, 2)
}

// TestAnEventSurvivesAFailureAtTheThirdOfEachSixDatabaseCalls fails the third call of an
// event's handling and each sixth one after it.
//
// Fails where such a failed call leaves the database apart from a handling where nothing fails.
func TestAnEventSurvivesAFailureAtTheThirdOfEachSixDatabaseCalls(t *testing.T) {
	t.Parallel()
	survivesEachDatabaseFailureFrom(t, 3)
}

// TestAnEventSurvivesAFailureAtTheFourthOfEachSixDatabaseCalls fails the fourth call of an
// event's handling and each sixth one after it.
//
// Fails where such a failed call leaves the database apart from a handling where nothing fails.
func TestAnEventSurvivesAFailureAtTheFourthOfEachSixDatabaseCalls(t *testing.T) {
	t.Parallel()
	survivesEachDatabaseFailureFrom(t, 4)
}

// TestAnEventSurvivesAFailureAtTheFifthOfEachSixDatabaseCalls fails the fifth call of an
// event's handling and each sixth one after it.
//
// Fails where such a failed call leaves the database apart from a handling where nothing fails.
func TestAnEventSurvivesAFailureAtTheFifthOfEachSixDatabaseCalls(t *testing.T) {
	t.Parallel()
	survivesEachDatabaseFailureFrom(t, 5)
}

// TestAnEventSurvivesAFailureAtTheSixthOfEachSixDatabaseCalls fails the sixth call of an
// event's handling and each sixth one after it.
//
// Fails where such a failed call leaves the database apart from a handling where nothing fails.
func TestAnEventSurvivesAFailureAtTheSixthOfEachSixDatabaseCalls(t *testing.T) {
	t.Parallel()
	survivesEachDatabaseFailureFrom(t, 6)
}

const databaseFailureStride = 6

func survivesEachDatabaseFailureFrom(t *testing.T, first int) {
	for _, event := range eventCases() {
		t.Run(event.name, func(t *testing.T) {
			t.Parallel()
			rig := startEventRig(t)
			want := rig.factsWhereNothingFails(t, event, firstEventNumber)
			for n := first; ; n += databaseFailureStride {
				number := firstEventNumber + n
				rig.failing.failNth(eventGUID(number), n)
				rig.deliver(t, event, number)
				awaitAcknowledged(t, rig.client)
				refused := rig.failing.refused(eventGUID(number))
				if apart := factsApart(databaseFacts(t, rig.pool, number), want); apart != "" {
					t.Errorf("after call %d of the handling failed once, the database is not as where nothing fails.\nThe call that failed: %q\n%s", n, refused, apart)
				}
				if len(refused) == 0 {
					if n == 1 {
						t.Error("the event's handling made no database call that the test could fail")
					}
					return
				}
			}
		})
	}
}

func TestAnEventWhoseWriteKeepsFailingIsKeptAndReplayed(t *testing.T) {
	t.Parallel()
	for _, event := range eventCases() {
		if event.group {
			continue
		}
		t.Run(event.name, func(t *testing.T) {
			t.Parallel()
			rig := startEventRig(t)
			want := rig.factsWhereNothingFails(t, event, firstEventNumber)
			const number = firstEventNumber + 1
			rig.failing.failMatching(eventGUID(number), event.write)
			rig.deliver(t, event, number)
			awaitAcknowledged(t, rig.client)
			if refused := rig.failing.refused(eventGUID(number)); len(refused) < eventDeliveryLimit {
				t.Errorf("the write failed %d times before the event was acknowledged, want at each of %d deliveries", len(refused), eventDeliveryLimit)
			}
			if kept := rig.kept(t, number); len(kept) != 1 || kept[0] == "" {
				t.Errorf("at the limit the database keeps %q for the event, want one row with its error", kept)
			}
			var lines []map[string]any
			for _, line := range rig.logs() {
				if line["level"] == "INFO" && line["delivery_guid"] == eventGUID(number) && line["error"] != nil {
					lines = append(lines, line)
				}
			}
			if len(lines) != 1 {
				t.Errorf("the lines that say the event is kept are %v, want one with its id and its error", lines)
			}
			if got, want := rig.unapplied(), map[string]int64{string(event.part) + " kept": 1}; !maps.Equal(got, want) {
				t.Errorf("the counts of what was not applied are %v, want %v", got, want)
			}

			rig.failing.release()
			rig.reconcile.runOnce(t.Context())
			if apart := factsApart(databaseFacts(t, rig.pool, number), want); apart != "" {
				t.Errorf("after the next pass the database is not as where nothing fails.\n%s", apart)
			}
			if kept := rig.kept(t, number); len(kept) != 0 {
				t.Errorf("after the next pass the event is still kept: %q", kept)
			}
		})
	}
}

func TestAHeadAndAWindowThatBothFailAreBothKept(t *testing.T) {
	t.Parallel()
	rig := startEventRig(t)
	rig.failing.failMatching(eventGUID(firstEventNumber), eitherOf(writesHead, writesWindowFacts))
	rig.deliver(t, eventCases()[0], firstEventNumber)
	awaitAcknowledged(t, rig.client)
	rig.failing.release()
	rig.reconcile.runOnce(t.Context())
	facts := databaseFacts(t, rig.pool, firstEventNumber)
	if len(facts["pull_request_heads"]) != 1 {
		t.Errorf("after the next pass the pull request has no head; the calls that failed: %q", rig.failing.refused(eventGUID(firstEventNumber)))
	}
	if len(facts["pull_request_window_facts"]) == 0 && len(facts["merge_window_repairs"]) == 0 {
		t.Error("after the next pass the window holds neither the pull request's facts nor a repair row for it")
	}
}

func TestAMergeWhoseHeadCannotBeStoredIsGivenUp(t *testing.T) {
	t.Parallel()
	rig := startEventRig(t)
	const number = firstEventNumber
	event := eventCaseNamed(t, "pull request merged")
	event.seed(t, rig.pool, number)
	refuseHeadValues(t, rig.pool, number)
	rig.publish(t, event, number)
	awaitAcknowledged(t, rig.client)
	rig.requireGivenUp(t, partPullRequest, eventGUID(number), event.envelope(t, eventGUID(number), number).Topic)
}

func TestAnEventComesBackWhenPostgreSQLRefusesOneWriteOfItsHeadsBatch(t *testing.T) {
	t.Parallel()
	rig := startEventRig(t)
	event := eventCaseNamed(t, "pull request opened")
	want := rig.factsWhereNothingFails(t, event, firstEventNumber)
	const number = firstEventNumber + 1
	if _, err := rig.pool.Exec(t.Context(), fmt.Sprintf(`
		create sequence writes_of_the_batch;
		create function refuse_the_first_write() returns trigger language plpgsql as $$
			begin
				if nextval('writes_of_the_batch') = 1 then
					raise exception 'refused once' using errcode = 'lock_not_available';
				end if;
				return new;
			end;
		$$;
		create trigger refuse_the_first_write before update of read_inputs_digest on pull_request_heads
			for each row when (new.number = %d) execute function refuse_the_first_write()`, number)); err != nil {
		t.Fatal(err)
	}
	rig.deliver(t, event, number)
	awaitAcknowledged(t, rig.client)
	if writes := count(t, t.Context(), rig.pool, `select last_value from writes_of_the_batch where is_called`); writes != 2 {
		t.Errorf("the batch wrote the read inputs %d times, want twice: once refused, and once at the next delivery", writes)
	}
	if apart := factsApart(databaseFacts(t, rig.pool, number), want); apart != "" {
		t.Errorf("after the next delivery the database is not as where nothing fails.\n%s", apart)
	}
	if kept, counted := rig.kept(t, number), rig.unapplied(); len(kept) != 0 || len(counted) != 0 {
		t.Errorf("the event is kept as %q and counted as %v, want neither: a later delivery applied it", kept, counted)
	}
}

func refuseHeadValues(t *testing.T, pool *store.Pool, number int) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), fmt.Sprintf(`
		create function refuse_the_value() returns trigger language plpgsql as $$
			begin raise exception 'a value that cannot be stored' using errcode = 'data_exception'; end;
		$$;
		create trigger refuse_the_value before insert on pull_request_heads
			for each row when (new.number = %d) execute function refuse_the_value()`, number)); err != nil {
		t.Fatal(err)
	}
}

func TestAnEventIsNotAcknowledgedUntilItIsKept(t *testing.T) {
	t.Parallel()
	t.Run("the kept event's own write", func(t *testing.T) {
		t.Parallel()
		requireNoAcknowledgementUntilKept(t, writesHead, writesOwedEnvelope,
			`select exists (select from pull_request_heads where number = $1)
				or exists (select from delivery_owed_envelopes where delivery_guid = 'event-of-' || $1::integer)`)
	})
	t.Run("the window's repair row", func(t *testing.T) {
		t.Parallel()
		requireNoAcknowledgementUntilKept(t, writesWindowFacts, writesWindowRepair,
			`select exists (select from pull_request_window_facts where number = $1)
				or exists (select from merge_window_repairs where number = $1)`)
	})
	t.Run("the repair row after the kept event", func(t *testing.T) {
		t.Parallel()
		rig := startEventRig(t)
		guid, applies := eventGUID(firstEventNumber), eitherOf(writesHead, writesWindowFacts)
		rig.failing.failMatching(guid, eitherOf(applies, writesWindowRepair))
		rig.deliver(t, eventCases()[0], firstEventNumber)
		waitFor(t, func() bool { return slices.ContainsFunc(rig.failing.refused(guid), writesWindowRepair.MatchString) },
			func() string {
				return fmt.Sprintf("no repair row was refused; the calls that failed: %q", rig.failing.refused(guid))
			})
		if saved := rig.kept(t, firstEventNumber); len(saved) != 1 {
			t.Errorf("the event is saved %d times when its repair row is refused, want once: the repair row must be the last write", len(saved))
		}
		rig.failing.failMatching(guid, applies)
		awaitAcknowledged(t, rig.client)
		want := map[string]int64{"pull_request kept": 1, "merge_window kept": 1}
		if got := rig.unapplied(); !maps.Equal(got, want) {
			t.Errorf("the counts of what was not applied are %v, want %v: the event was saved at one delivery and its repair row written at a later one", got, want)
		}
		if saved, repairs := rig.kept(t, firstEventNumber), count(t, t.Context(), rig.pool, `select count(*) from merge_window_repairs where number = $1`, firstEventNumber); len(saved) != 1 || repairs != 1 {
			t.Errorf("the event is saved %d times with %d repair rows, want one of each", len(saved), repairs)
		}
	})
}

func requireNoAcknowledgementUntilKept(t *testing.T, apply, keep *regexp.Regexp, keptOrDone string) {
	t.Helper()
	rig := startEventRig(t)
	guid := eventGUID(firstEventNumber)
	before := deliveryConsumerInfo(t, rig.client).Delivered.Consumer
	rig.failing.failMatching(guid, eitherOf(apply, keep))
	rig.deliver(t, eventCases()[0], firstEventNumber)
	last := streamLastSeq(t, rig.client)
	var deliveries uint64
	acknowledged := false
	waitFor(t, func() bool {
		info := deliveryConsumerInfo(t, rig.client)
		deliveries, acknowledged = info.Delivered.Consumer-before, info.AckFloor.Stream >= last
		return acknowledged || deliveries >= deliveriesOfAnOutage
	}, func() string { return fmt.Sprintf("the event was delivered %d times", deliveries) })
	refused := rig.failing.refused(guid)
	keeps := 0
	for _, call := range refused {
		if keep.MatchString(call) {
			keeps++
		}
	}
	if acknowledged {
		t.Errorf("the event was acknowledged after %d deliveries, while its writes still failed: %d calls failed, %d of them the write that keeps it",
			deliveries, len(refused), keeps)
	} else if keeps == 0 {
		t.Errorf("in %d deliveries no write that keeps the event was tried; the calls that failed: %q", deliveries, refused)
	}
	if counted := rig.unapplied(); len(counted) != 0 {
		t.Errorf("before the event was kept, the counts of what was not applied are %v, want none", counted)
	}

	rig.failing.release()
	awaitAcknowledged(t, rig.client)
	var held bool
	if err := rig.pool.QueryRow(t.Context(), keptOrDone, firstEventNumber).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if !held {
		t.Error("once the database worked, the event was neither kept nor done")
	}
}

func eitherOf(one, other *regexp.Regexp) *regexp.Regexp {
	return regexp.MustCompile(one.String() + "|" + other.String())
}
