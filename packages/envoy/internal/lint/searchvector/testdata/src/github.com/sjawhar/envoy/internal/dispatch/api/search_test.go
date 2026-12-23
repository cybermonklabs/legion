package api

import "testing"

func TestARowIsRead(t *testing.T) {
	var x tx
	x.Exec("select s.search from search_items s") // allowed: a test file is not read
}
