package store

import (
	"fmt"
	"testing"
)

const (
	reviewsPersonNewestIndexVersion = 20261229070214
	reviewsParentOwnerIndexVersion  = 20261229070231
)

func TestThePersonNewestIndexBuildHoldsOffNoWriteOfArtifactReviews(t *testing.T) {
	t.Parallel()
	requireAReviewIndexBuildHoldsOffNoWrite(t, reviewsPersonNewestIndexVersion, "artifact_reviews_person_newest", "person")
}

func TestTheParentOwnerIndexBuildHoldsOffNoWriteOfArtifactReviews(t *testing.T) {
	t.Parallel()
	requireAReviewIndexBuildHoldsOffNoWrite(t, reviewsParentOwnerIndexVersion, "artifact_reviews_parent_owner", "parent_owner")
}

func requireAReviewIndexBuildHoldsOffNoWrite(t *testing.T, version int, index, kind string) {
	t.Helper()
	review := func(document int) string {
		return fmt.Sprintf(`insert into artifact_reviews (artifact_id, version, state, kind, actor)
			values ('00000000-0000-4000-8000-%012d', 1, 'approved', '%s', '{"kind":"user","id":"alice"}')`, document, kind)
	}
	requireTheConcurrentBuildHoldsOffNoWrite(t, concurrentBuild{
		version: version, index: index, table: "artifact_reviews",
		seed: []string{
			`insert into projects (key, name, default_assignee) values ('RVIX', 'Review index build', 'alice@d.example')`,
			`insert into artifacts (id, project_key, slug, name, kind, created_by)
			 select ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, 'RVIX', 'spec-' || n, 'spec-' || n || '.md', 'doc', '{"kind":"user","id":"alice"}'
			 from generate_series(1, 3) n`,
			review(1),
		},
		older:  []string{review(2)},
		beside: review(3),
	})
}
