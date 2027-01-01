package store

import (
	"fmt"
	"testing"
)

const (
	asksDeclinedByIndexVersion             = 20270101043303
	reviewsCarriedUnderRequestIndexVersion = 20270101043304
)

func TestTheIndexOfDeclinesHoldsOffNoWriteOfAsks(t *testing.T) {
	t.Parallel()
	declined := func(question int) string {
		return fmt.Sprintf(`insert into asks (issue_key, author, question, state, resolution)
			values ('DCIX-1', '{"kind":"session","id":"ses_asker"}', 'Question %d?', 'resolved',
			        '{"kind":"declined","reason":"","at":"2027-01-01T00:00:00Z","actor":{"kind":"user","id":"alice"}}')`, question)
	}
	requireTheConcurrentBuildHoldsOffNoWrite(t, concurrentBuild{
		version: asksDeclinedByIndexVersion, index: "asks_declined_by", table: "asks",
		seed: []string{
			`insert into projects (key, name, default_assignee) values ('DCIX', 'Decline index build', 'alice')`,
			`insert into issues (key, project_key, number, title, created_by, rank) values ('DCIX-1', 'DCIX', 1, 'Declined', '{"kind":"user","id":"alice"}', 'a0')`,
			declined(1),
		},
		older:  []string{declined(2)},
		beside: declined(3),
	})
}

func TestTheIndexOfApprovalsCarriedUnderARequestHoldsOffNoWriteOfArtifactReviews(t *testing.T) {
	t.Parallel()
	const request = "00000000-0000-4000-8000-000000000009"
	carried := func(document int) string {
		return fmt.Sprintf(`insert into artifact_reviews (artifact_id, version, state, kind, actor, ask_id, carries_version)
			values ('00000000-0000-4000-8000-%012d', 2, 'approved', 'person', '{"kind":"user","id":"alice"}', '%s', 1)`, document, request)
	}
	requireTheConcurrentBuildHoldsOffNoWrite(t, concurrentBuild{
		version: reviewsCarriedUnderRequestIndexVersion, index: "artifact_reviews_carried_under_request", table: "artifact_reviews",
		seed: []string{
			`insert into projects (key, name, default_assignee) values ('CRIX', 'Carry index build', 'alice')`,
			`insert into artifacts (id, project_key, slug, name, kind, created_by)
			 select ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, 'CRIX', 'spec-' || n, 'spec-' || n || '.md', 'doc', '{"kind":"user","id":"alice"}'
			 from generate_series(1, 3) n`,
			fmt.Sprintf(`insert into asks (id, artifact_id, author, question) values ('%s', '00000000-0000-4000-8000-000000000001', '{"kind":"session","id":"ses_asker"}', 'Is it right?')`, request),
			carried(1),
		},
		older:  []string{carried(2)},
		beside: carried(3),
	})
}
