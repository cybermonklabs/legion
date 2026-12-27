package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// DeliveryFrameReport is what listeners reported of one stored frame of a post. A frame has both
// facts where one listener withheld it and another handed it on as an ordinary comment.
type DeliveryFrameReport struct {
	WithheldReason string
	ShownAsComment bool
}

// RecordDeliveryFrameReport adds report to what is recorded of the post's frame that the stream
// stored under eventID, and returns the whole. The first withheld reason stays, and a later report
// takes neither fact back.
//
// A caller locks the post's attempts at the report's target after this write, and a sender that
// records an outcome locks its attempt before ReadDeliveryFrameReport. So one of the two always sees
// the other, also for a post with no owner to lock.
func RecordDeliveryFrameReport(
	ctx context.Context, tx pgx.Tx, postID, eventID string, report DeliveryFrameReport,
) (DeliveryFrameReport, error) {
	var recorded DeliveryFrameReport
	if err := tx.QueryRow(ctx, `
		insert into public.delivery_frame_reports as frame (post_id, event_id, withheld_reason, shown_as_comment)
		values ($1, $2, nullif($3, ''), $4)
		on conflict (post_id, event_id) do update
		set withheld_reason = coalesce(frame.withheld_reason, excluded.withheld_reason),
		    shown_as_comment = frame.shown_as_comment or excluded.shown_as_comment
		returning coalesce(withheld_reason, ''), shown_as_comment
	`, postID, eventID, report.WithheldReason, report.ShownAsComment).Scan(&recorded.WithheldReason, &recorded.ShownAsComment); err != nil {
		return DeliveryFrameReport{}, fmt.Errorf("record a listener's report of a frame of post %s: %w", postID, err)
	}
	return recorded, nil
}

// ReadDeliveryFrameReport reads what is recorded of the post's frame that the stream stored under
// eventID: neither fact where no listener reported it.
func ReadDeliveryFrameReport(ctx context.Context, tx pgx.Tx, postID, eventID string) (DeliveryFrameReport, error) {
	var report DeliveryFrameReport
	err := tx.QueryRow(ctx, `
		select coalesce(withheld_reason, ''), shown_as_comment from public.delivery_frame_reports
		where post_id = $1 and event_id = $2
	`, postID, eventID).Scan(&report.WithheldReason, &report.ShownAsComment)
	if errors.Is(err, pgx.ErrNoRows) {
		return DeliveryFrameReport{}, nil
	}
	if err != nil {
		return DeliveryFrameReport{}, fmt.Errorf("read the reports of a frame of post %s: %w", postID, err)
	}
	return report, nil
}
