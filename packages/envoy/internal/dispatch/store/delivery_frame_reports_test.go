package store_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const deliveryFrameReportsVersion = 20261227120000

func TestDeliveryFrameReportsHoldOneRowForEachFrameOfAPost(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := storetest.WithTestDeadline(t, enterPostAttemptDatabase(t))
	if _, err := database.MigrateVersions(ctx, nil, []int{deliveryFrameReportsVersion}); err != nil {
		t.Fatalf("apply the frame reports to a database with no post table: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into public.delivery_frame_reports (post_id, event_id, withheld_reason)
		values ($1, 'frame-1', 'project_not_held'), ($1, 'frame-2', null), ($2, 'frame-1', null)
	`, enterPostAttemptTestA, enterPostAttemptTestB); err != nil {
		t.Fatalf("record two frames of one post and one event id of two posts: %v", err)
	}
	var defaulted bool
	if err := database.Pool.QueryRow(ctx, `
		select bool_and(not shown_as_comment and reported_at is not null) from public.delivery_frame_reports
	`).Scan(&defaulted); err != nil {
		t.Fatalf("read the defaults: %v", err)
	}
	if !defaulted {
		t.Error("a report that names no card reads as one, or has no time")
	}
	_, err := database.Pool.Exec(ctx, `
		insert into public.delivery_frame_reports (post_id, event_id, shown_as_comment) values ($1, 'frame-1', true)
	`, enterPostAttemptTestA)
	enterPostAttemptRequirePgError(t, err, "23505")
}
