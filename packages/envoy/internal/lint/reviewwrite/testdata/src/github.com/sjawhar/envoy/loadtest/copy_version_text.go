package loadtest

import "github.com/jackc/pgx/v5"

func writeReviewSums(exec func(string, ...any)) {
	exec(`update public.artifact_reviews r set content_sha256 = written.sum
		from unnest($1::uuid[], $2::text[]) as written(id, sum) where r.id = written.id`) // allowed: the copy's one content_sha256 rewrite
	exec(`update public.artifact_reviews set content_sha256 = $2, state = 'approved' where id = $1`)                                    // want `^reviewwrite: a write of artifact_reviews outside`
	exec(`update public.artifact_reviews set event_seq = $2 where id = $1`)                                                             // want `^reviewwrite: a write of artifact_reviews outside`
	exec(`update public.artifact_reviews set content_sha256 = $2 where id = $1; update public.artifact_reviews set state = 'approved'`) // want `^reviewwrite: a write of artifact_reviews outside`
	exec(`insert into public.artifact_reviews (id) values ($1)`)                                                                        // want `^reviewwrite: a write of artifact_reviews outside`
}

var copyReviews = pgx.Identifier{"artifact_reviews"} // want `^reviewwrite: a pgx\.Identifier naming artifact_reviews, which a CopyFrom writes rows into, outside docs\.QueueReview`
