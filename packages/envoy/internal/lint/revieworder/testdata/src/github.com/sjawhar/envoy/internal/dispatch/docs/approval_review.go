// Package docs declares the reviews' order, and reads the newest review in it.
package docs

// ReviewOrder is the order the reviews' events committed.
const ReviewOrder = `event_seq desc nulls last, created_at desc, artifact_reviews.id desc`

// newestReviewQuery reads the newest review in ReviewOrder.
const newestReviewQuery = `
	select id
	from artifact_reviews
	where artifact_id = $1
	order by ` + ReviewOrder + `
	limit 1` // allowed: the order held, through the constant

// oldestFirst is a statement written with the order 0120 replaced, declared as a constant: its
// name and its value fold to one statement, one offence, reported at the name.
const oldestFirst = "select id from artifact_reviews where artifact_id = $1 order by created_at, id limit 1" // want `^revieworder: the clause "order by created_at, id" of a read of artifact_reviews orders its rows otherwise than docs\.ReviewOrder`
