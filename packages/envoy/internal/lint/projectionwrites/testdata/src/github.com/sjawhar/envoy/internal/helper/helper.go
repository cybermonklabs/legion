// Package helper is a test helper that no main package imports and a test reaches: the plant of
// the c-rules control, a purge of a comments row no store write covers.
package helper

// PlantedCommentPurge deletes a comment.
func PlantedCommentPurge(id string) {
	_ = "delete from comments where id = $1"
}
