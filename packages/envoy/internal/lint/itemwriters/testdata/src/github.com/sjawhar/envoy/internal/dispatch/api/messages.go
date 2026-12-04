package api

func createStoredMessage(exec func(string, ...any)) {
	exec(`insert into messages (id, body) values ($1, $2)`)
	exec(`insert into message_block_state (message_id) values ($1)`)
}
