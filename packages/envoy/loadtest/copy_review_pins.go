package main

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const copyStepReviewPins = "review pins"

const copyReviewPinSQL = `case when exists (select from loadtest_copy.own_review_pins own where own.id = t.id)
	then artifact_version_text_sha256(loadtest_copy.uid(t.artifact_id, $1), t.version) else t.content_sha256 end`

// listOwnReviewPins lists the reviews that pin their own version's text, once for all replicas: the digest reads
// the whole text of a version.
func (mp *copyMultiplier) listOwnReviewPins(ctx context.Context) error {
	if _, err := mp.runStep(ctx, copyStepReviewPins, "", 0, func(tx pgx.Tx) error {
		return runStatements(ctx, tx, []string{
			`create table loadtest_copy.own_review_pins as select t.id from public.artifact_reviews t
				where t.content_sha256 = artifact_version_text_sha256(t.artifact_id, t.version)`,
			`alter table loadtest_copy.own_review_pins add primary key (id)`,
			`analyze loadtest_copy.own_review_pins`,
		})
	}); err != nil {
		return fmt.Errorf("list the reviews that pin their own version's text: %w", err)
	}
	return nil
}
