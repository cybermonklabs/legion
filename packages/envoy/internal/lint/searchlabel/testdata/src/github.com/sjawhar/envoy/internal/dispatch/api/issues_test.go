package api

import "testing"

func TestAMoveIsSeeded(t *testing.T) {
	var x tx
	x.Exec("update issues set project_key = $2 where key = $1") // allowed: a test file is not read
	set := func(string, any) {}
	set("project_key", "OTHER") // allowed: a test file is not read
}
