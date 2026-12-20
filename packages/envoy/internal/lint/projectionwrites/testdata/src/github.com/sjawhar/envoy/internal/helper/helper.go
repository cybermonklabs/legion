// Package helper is a test helper that no main package imports and a test reaches. It holds the
// plant, a write the rule refuses: a purge of a comments row that no store write covers.
package helper

// PlantedCommentPurge deletes a comment.
func PlantedCommentPurge(id string) {
	_ = "delete from comments where id = $1"
}
