package outbox

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/cybermonklabs/legion/packages/envoy/roleresolution"
)

func TestAClaimStatedAgainUnderItsEventLeavesTheRoleHeld(t *testing.T) {
	t.Parallel()
	const (
		role    = "claim-retry-role"
		before  = "claim-retry-before"
		first   = "019a1c0a-3333-7000-8000-000000000001"
		second  = "019a1c0a-3333-7000-8000-000000000002"
		earlier = int64(9430010)
		later   = int64(9430011)
	)
	ctx := context.Background()
	database := storetest.Open(t)
	deps := Deps{Store: database}
	deps.lanes = newLanes(func() {})
	resolved := fixtureTime
	record := func(event int64, holder, parent string, at time.Time) {
		t.Helper()
		claims := graphWrite{claims: []graphstore.Claim{
			{
				FromKind: graphstore.KindRole, FromID: role, Kind: graphstore.TupleHeldBy,
				ToKind: graphstore.KindSession, ToID: holder, At: at, Who: graphWriter, SourceEvent: event,
			},
			partOf(graphstore.KindSession, first, graphstore.KindRole, parent, at, event),
		}}
		if _, _, err := recordBatch(ctx, deps, []outcome{{id: event, state: released}}, uuid.New(), claims); err != nil {
			t.Fatalf("record event %d: %v", event, err)
		}
	}
	record(earlier, first, role, resolved)
	record(later, second, before, resolved.Add(time.Second))
	record(earlier, first, role, resolved.Add(2*time.Second))

	if holder := currentHolder(t, database, role); holder != second {
		t.Fatalf("the role is held by %q after the retry of event %d, want %s, the holder event %d resolved: a retry that loses its assertion and keeps its retraction leaves nobody holding the role",
			holder, earlier, second, later)
	}
	want := []claimTuple{
		{Kind: graphstore.TupleHeldBy, ToKind: graphstore.KindSession, ToID: first, Asserted: true},
		{Kind: graphstore.TupleHeldBy, ToKind: graphstore.KindSession, ToID: first, Asserted: false},
		{Kind: graphstore.TupleHeldBy, ToKind: graphstore.KindSession, ToID: second, Asserted: true},
	}
	if history := claimTuples(t, database, role); !slices.Equal(history, want) {
		t.Fatalf("the role's claim reads %+v, want %+v: the retry appends no row", history, want)
	}
	parts, err := graphstore.CurrentOut(ctx, database.Pool, graphstore.KindSession, first, []string{graphstore.TuplePartOf})
	if err != nil {
		t.Fatalf("read what %s is part of: %v", first, err)
	}
	if len(parts) != 1 || parts[0].ToID != before {
		t.Fatalf("%s is part of %+v after the retry, want %s alone", first, parts, before)
	}
}

func TestARetriedEventLeavesTheHolderANewerEventStated(t *testing.T) {
	t.Parallel()
	const (
		role    = "claim-older-role"
		first   = "019a1c0a-5555-7000-8000-000000000001"
		second  = "019a1c0a-5555-7000-8000-000000000002"
		stated  = int64(9450009)
		retried = int64(9450010)
		newer   = int64(9450011)
	)
	database := storetest.Open(t)
	deps := Deps{Store: database}
	deps.lanes = newLanes(func() {})
	resolved := fixtureTime
	statedAt, retriedAt, newerAt := resolved, resolved.Add(time.Second), resolved.Add(2*time.Second)
	recordResolution(t, deps, role, stated, first, statedAt)
	recordResolution(t, deps, role, retried, first, retriedAt)
	held := []claimTuple{{Kind: graphstore.TupleHeldBy, ToKind: graphstore.KindSession, ToID: first, Asserted: true}}
	if history := claimTuples(t, database, role); !slices.Equal(history, held) {
		t.Fatalf("the role's claim reads %+v after event %d resolved %s again, want %+v: a claim the role holds already appends no row",
			history, retried, first, held)
	}
	if rows := tuplesUnder(t, database, retried); rows != 0 {
		t.Fatalf("the log holds %d row(s) under event %d after it resolved the holder the role holds, want none: the log holds event %d's row alone",
			rows, retried, stated)
	}
	recordResolution(t, deps, role, newer, second, newerAt)
	recordResolution(t, deps, role, retried, first, retriedAt)

	if holder := currentHolder(t, database, role); holder != second {
		t.Fatalf("the role is held by %q after the retry of event %d, want %s, the holder event %d stated: an older resolution never moves a claim a newer one stated",
			holder, retried, second, newer)
	}
	if rows := tuplesUnder(t, database, retried); rows != 0 {
		t.Fatalf("the log holds %d row(s) under event %d after its retry, want none: the retry appends no row", rows, retried)
	}
	want := []claimTuple{
		{Kind: graphstore.TupleHeldBy, ToKind: graphstore.KindSession, ToID: first, Asserted: true},
		{Kind: graphstore.TupleHeldBy, ToKind: graphstore.KindSession, ToID: first, Asserted: false},
		{Kind: graphstore.TupleHeldBy, ToKind: graphstore.KindSession, ToID: second, Asserted: true},
	}
	if history := claimTuples(t, database, role); !slices.Equal(history, want) {
		t.Fatalf("the role's claim reads %+v after the retry of event %d, want %+v: the retry appends no row", history, retried, want)
	}
}

func TestARetriedEventLeavesARoleANewerEventUnclaimedUnheld(t *testing.T) {
	t.Parallel()
	const (
		role    = "claim-unclaimed-role"
		first   = "019a1c0a-6666-7000-8000-000000000001"
		stated  = int64(9460009)
		retried = int64(9460010)
		newer   = int64(9460011)
	)
	database := storetest.Open(t)
	deps := Deps{Store: database}
	deps.lanes = newLanes(func() {})
	resolved := fixtureTime
	statedAt, retriedAt, newerAt := resolved, resolved.Add(time.Second), resolved.Add(2*time.Second)
	recordResolution(t, deps, role, stated, first, statedAt)
	recordResolution(t, deps, role, retried, first, retriedAt)
	recordResolution(t, deps, role, newer, "", newerAt)
	recordResolution(t, deps, role, retried, first, retriedAt)

	if holder := currentHolder(t, database, role); holder != "" {
		t.Fatalf("the role is held by %q after the retry of event %d, want none, as event %d left it unclaimed: an older resolution never moves a claim a newer one stated",
			holder, retried, newer)
	}
	if rows := tuplesUnder(t, database, retried); rows != 0 {
		t.Fatalf("the log holds %d row(s) under event %d after its retry, want none: the retry appends no row", rows, retried)
	}
	want := []claimTuple{
		{Kind: graphstore.TupleHeldBy, ToKind: graphstore.KindSession, ToID: first, Asserted: true},
		{Kind: graphstore.TupleHeldBy, ToKind: graphstore.KindSession, ToID: first, Asserted: false},
	}
	if history := claimTuples(t, database, role); !slices.Equal(history, want) {
		t.Fatalf("the role's claim reads %+v after the retry of event %d, want %+v: the retry appends no row", history, retried, want)
	}
}

func TestALaterResolutionRecordedUnderAnOlderEventMovesTheRole(t *testing.T) {
	t.Parallel()
	const (
		role   = "claim-later-resolution-role"
		first  = "019a1c0a-7777-7000-8000-000000000001"
		second = "019a1c0a-7777-7000-8000-000000000002"
		older  = int64(9470010)
		newer  = int64(9470011)
	)
	database := storetest.Open(t)
	deps := Deps{Store: database}
	deps.lanes = newLanes(func() {})
	firstAt := fixtureTime
	secondAt := firstAt.Add(time.Second)
	recordResolution(t, deps, role, newer, first, firstAt)
	recordResolution(t, deps, role, older, second, secondAt)

	if holder := currentHolder(t, database, role); holder != second {
		t.Fatalf("the role is held by %q after a resolution at %s recorded under the older event %d, want %s: claims are ordered by when their holder was resolved",
			holder, secondAt.Format(time.RFC3339Nano), older, second)
	}
	want := []claimTuple{
		{Kind: graphstore.TupleHeldBy, ToKind: graphstore.KindSession, ToID: first, Asserted: false},
		{Kind: graphstore.TupleHeldBy, ToKind: graphstore.KindSession, ToID: second, Asserted: true},
	}
	if under := claimTuplesUnder(t, database, role, older); !slices.Equal(under, want) {
		t.Fatalf("the role's claim under event %d reads %+v, want %+v: the resolution at %s retracts %s and asserts %s under the event its batch recorded it under",
			older, under, want, secondAt.Format(time.RFC3339Nano), first, second)
	}
}

func recordResolution(t *testing.T, deps Deps, role string, event int64, holder string, resolvedAt time.Time) {
	t.Helper()
	reached := resolvedRoleWrite(t, deps, role, event, holder, resolvedAt)
	if _, _, err := recordBatch(context.Background(), deps, []outcome{{id: event, state: released}}, uuid.New(), reached); err != nil {
		t.Fatalf("record event %d: %v", event, err)
	}
}

func resolvedRoleWrite(t *testing.T, deps Deps, role string, event int64, holder string, resolvedAt time.Time) graphWrite {
	t.Helper()
	resolution := roleresolution.Resolution{State: roleresolution.Unclaimed}
	if holder != "" {
		resolution = roleresolution.Resolution{State: roleresolution.Live, Holder: holder}
	}
	routed := &batchEvent{
		pendingEvent: pendingEvent{event: model.Event{ID: event}},
		destinationsOf: []destination{{
			subject: subjectnamestest.RoleTopic(role), role: role,
			forward: forwardOf("", role, contracts.Envelope{}, resolution, nil, resolvedAt),
		}},
	}
	reads, err := readGraphFacts(context.Background(), deps, []*batchEvent{routed})
	if err != nil {
		t.Fatalf("read the graph facts of event %d: %v", event, err)
	}
	return deliveredGraph([]*batchEvent{routed}, reads, fixtureTime)
}

func tuplesUnder(t *testing.T, database *store.Store, event int64) int {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from graph_tuples where source_event = $1`, event).Scan(&rows); err != nil {
		t.Fatalf("read the rows under event %d: %v", event, err)
	}
	return rows
}

func claimTuplesUnder(t *testing.T, database *store.Store, role string, event int64) []claimTuple {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select kind, to_kind, to_id, asserted from graph_tuples
		where from_kind = $1 and from_id = $2 and kind = $3 and source_event = $4
		order by seq
	`, graphstore.KindRole, role, graphstore.TupleHeldBy, event)
	if err != nil {
		t.Fatalf("read the claims of %s under event %d: %v", role, event, err)
	}
	defer rows.Close()
	var claims []claimTuple
	for rows.Next() {
		var claim claimTuple
		if err := rows.Scan(&claim.Kind, &claim.ToKind, &claim.ToID, &claim.Asserted); err != nil {
			t.Fatalf("scan a claim of %s under event %d: %v", role, event, err)
		}
		claims = append(claims, claim)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the claims of %s under event %d: %v", role, event, err)
	}
	return claims
}
