package api

import "testing"

func TestACommentIsWritten(t *testing.T) {
	var x tx
	x.Exec("insert into comments (id) values ($1)", "c") // allowed: a test file is not read
}
