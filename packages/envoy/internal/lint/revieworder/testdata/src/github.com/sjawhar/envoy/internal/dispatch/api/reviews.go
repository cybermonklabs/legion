// Package api reads the reviews in each order the rule judges.
package api

import (
	"regexp"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// loadReviews is the plant: the order 0120 replaced, written for docs.ReviewOrder.
func loadReviews(query func(string, ...any)) {
	query(`select id, version, state from artifact_reviews where artifact_id = $1 order by created_at desc, id desc`) // want `^revieworder: the clause "order by created_at desc, id desc" of a read of artifact_reviews`
}

// old is the order migration 0120 replaced.
const old = "created_at desc, id desc"

// orders holds a statement of each shape the deleted control TestTheReviewOrderGuardReadsBothOrders
// judged, each written as the repository writes one: raw string lines spliced with the
// ReviewOrder constant.
func orders(query func(string, ...any)) {
	query("select id from artifact_reviews where artifact_id = $1 order by " +
		"event_seq desc nulls last, created_at desc, artifact_reviews.id desc limit 1") // allowed: ReviewOrder
	query("select id from artifact_reviews where artifact_id = $1 order by created_at desc, id desc limit 1") // want `^revieworder: the clause "order by created_at desc, id desc" of a read`
	query("select 1 from artifact_reviews where artifact_id = $1")                                            // allowed: a read that orders nothing
	query("select id from artifact_versions order by created_at desc")                                        // allowed: another table's order
	query("select r.id from asks a join artifact_reviews r on r.artifact_id = a.artifact_id " +               // want `^revieworder: the clause "order by r\.created_at desc, r\.id desc" of a read`
		"order by r.created_at desc, r.id desc limit 1")
	query("select count(*) from asks a join artifact_reviews r on r.artifact_id = a.artifact_id " + // allowed: a join that picks no newest row
		"where a.id = $1")
	query("select id from artifact_reviews where artifact_id = $1 order by version desc limit 1") // want `^revieworder: the clause "order by version desc" of a read`
	query("with approved as (select artifact_id, version, " +                                     // allowed: two windows, both in ReviewOrder
		"row_number() over (partition by artifact_id order by " + docs.ReviewOrder + ") as newest, " +
		"row_number() over (partition by artifact_id, version order by " + docs.ReviewOrder + ") as of_version " +
		"from artifact_reviews where artifact_id = any($1::uuid[])) " +
		"select ap.artifact_id from approved ap order by ap.artifact_id, ap.newest")
	query("with approved as (select artifact_id, version, " + // want `^revieworder: the clause "order by created_at desc, id desc" of a read`
		"row_number() over (partition by artifact_id order by " + old + ") as newest, " +
		"row_number() over (partition by artifact_id, version order by " + docs.ReviewOrder + ") as of_version " +
		"from artifact_reviews where artifact_id = any($1::uuid[])) " +
		"select ap.artifact_id from approved ap order by ap.artifact_id, ap.newest")
	query("with approved as (select artifact_id, version, " + // want `^revieworder: the clause "order by created_at desc, id desc" of a read`
		"row_number() over (partition by artifact_id order by " + docs.ReviewOrder + ") as newest, " +
		"row_number() over (partition by artifact_id, version order by " + old + ") as of_version " +
		"from artifact_reviews where artifact_id = any($1::uuid[])) " +
		"select ap.artifact_id from approved ap order by ap.artifact_id, ap.newest")
	query("with approved as (select artifact_id, version, " + // want `^revieworder: the clause "order by coalesce\(version, 0\) desc, created_at desc, id desc" of a read`
		"row_number() over (partition by artifact_id order by " + docs.ReviewOrder + ") as newest, " +
		"row_number() over (partition by artifact_id, version order by " + "coalesce(version, 0) desc, " + old + ") as of_version " +
		"from artifact_reviews where artifact_id = any($1::uuid[])) " +
		"select ap.artifact_id from approved ap order by ap.artifact_id, ap.newest")
	query("select covered.id from artifacts covered cross join lateral (select artifact_reviews.version " + // allowed: another table's id beside the reviews in ReviewOrder
		"from artifact_reviews where artifact_reviews.artifact_id = covered.id order by " + docs.ReviewOrder + " limit 1) approved " +
		"order by covered.issue_key, covered.id")
	query("select covered.id from artifacts covered cross join lateral (select artifact_reviews.version " + // want `^revieworder: the clause "order by artifact_reviews\.id" of a read`
		"from artifact_reviews where artifact_reviews.artifact_id = covered.id order by " + docs.ReviewOrder + " limit 1) approved " +
		"order by artifact_reviews.id")
	query("select r.id from artifact_reviews as r where r.artifact_id = $1 order by r.created_at desc limit 1") // want `^revieworder: the clause "order by r\.created_at desc" of a read`
}

// readsAndOrders is the rule's own pattern, its words apart by \s+.
var readsAndOrders = regexp.MustCompile(`\bfrom\s+artifact_reviews\b.*\border\s+by\s+created_at\b`) // allowed: the pattern folds to no read of the table
