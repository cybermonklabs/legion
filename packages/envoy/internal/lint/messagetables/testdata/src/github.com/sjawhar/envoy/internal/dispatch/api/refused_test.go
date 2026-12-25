package api

import "testing"

func TestAMessageIsSeeded(t *testing.T) {
	var x tx
	x.Exec("insert into messages (issue_key, author, body) values ($1, $2, $3)") // allowed: a test file is not read
	_ = "message_deliveries"                                                     // allowed: a test file is not read
}
