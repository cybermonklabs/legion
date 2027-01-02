//go:build !testhooks

package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

const needsHooks = "this test sets a hook of the delivery package: run it with -tags testhooks"

var errNeedsTag = errors.New("this test calls a function that only a build with -tags testhooks has")

func setBeforeCommit(t testing.TB, _ *ciIntakeTuning, _ *func() error) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setClockOffset(t testing.TB, _ *ciIntakeTuning, _ time.Duration) {
	t.Helper()
	t.Fatal(needsHooks)
}

func clockOffset(*ciIntakeTuning) time.Duration { return 0 }

func setFetched(t testing.TB, _ *ciIntakeTuning, _ *func(int)) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setAfterFetch(t testing.TB, _ *ciIntakeTuning, _ *func(context.Context, int, error)) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setWatched(t testing.TB, _ *ciIntakeTuning, _ *func()) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setRecordWatchAttached(t testing.TB, _ *intakeTuning, _ *func()) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setBeforeRelease(t testing.TB, _ *intakeTuning, _ *func()) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setStopArmed(t testing.TB, _ *intakeTuning, _ *func()) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setChecked(t testing.TB, _ *intakeTuning, _ *func()) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setRetrying(t testing.TB, _ *intakeTuning, _ *func(*heldDurable, time.Duration)) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setSettingsWaiting(t testing.TB, _ *intakeTuning, _ *func(bool)) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setBeforeHandBackPublish(t testing.TB, _ *intakeDelivery, _ *func()) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setAfterHandBackAdmitted(t testing.TB, _ *intakeDelivery, _ *func()) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setBoundHook(t testing.TB, _ *Intake, _ func()) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setAttemptHook(t testing.TB, _ *Intake, _ func()) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setWaiting(t testing.TB, _ *WindowReconcile, _ func(time.Time, bool)) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setWaitingReadiness(t testing.TB, _ *WindowReconcile, _ func()) {
	t.Helper()
	t.Fatal(needsHooks)
}

// readinessAnchorsHeard reports whether setReadinessAsked hears when the repair stores a wait: here
// it does not, and readinessRefresh derives that time from the stored wait (readinessDueRow.persisted).
const readinessAnchorsHeard = false

func setReadinessAsked(testing.TB, *WindowReconcile, func(int, time.Time)) {}

func setLoopWaiting(t testing.TB, _ *duty.WokenLoop, _ func(time.Time, bool)) {
	t.Helper()
	t.Fatal(needsHooks)
}

func hearAttempts(*intakeTuning, func(*heldDurable)) { panic(needsHooks) }

func hearRetries(*intakeTuning, func(*heldDurable, time.Duration)) { panic(needsHooks) }

func copyHooks(_, _ *intakeTuning) {}

func UpsertPullRequest(context.Context, *store.Pool, DeliveryPullRequest) error { return errNeedsTag }

func RecordWindowEnvelope(context.Context, *store.Pool, []string, string) (bool, error) {
	return false, errNeedsTag
}

func RecordWindowEvents(context.Context, *store.Pool, *githubapp.Client, []string, map[string]string, map[string]json.RawMessage, string, ...CIRecords) error {
	return errNeedsTag
}

func CaughtUpWindowEventFeed() WindowEventFeed { panic(errNeedsTag) }

func RefreshRepositoryBranches(context.Context, *store.Pool, *events.Broker, *githubapp.Client) error {
	return errNeedsTag
}

type SessionGroup struct {
	ID        string
	Name      string
	Sessions  []string
	UpdatedBy model.Actor
	UpdatedAt time.Time
}

type SessionGroupUpdate struct {
	Name        *string
	Add, Remove []string
}

func CreateSessionGroup(context.Context, pgx.Tx, string, []string, model.Actor) (SessionGroup, error) {
	return SessionGroup{}, errNeedsTag
}

func UpdateSessionGroup(context.Context, pgx.Tx, string, SessionGroupUpdate, model.Actor) (SessionGroup, error) {
	return SessionGroup{}, errNeedsTag
}

func DeleteSessionGroup(context.Context, pgx.Tx, string) error { return errNeedsTag }

func getSessionGroup(context.Context, store.Queryer, string) (SessionGroup, error) {
	return SessionGroup{}, errNeedsTag
}

func lockSessionGroups(context.Context, pgx.Tx) error { return errNeedsTag }

func queueLockChanges(*pgx.Batch, *advisorystore.Batch) { panic(errNeedsTag) }
