package api

func openAskPrepared(exec func(string, ...any)) {
	exec(`insert into asks (id, body) values ($1, $2)`)
	exec(`insert into ask_block_state (ask_id) values ($1)`)
}

func writeAskEdit(exec func(string, ...any)) {
	exec(`UPDATE asks SET body = $2 WHERE id = $1`)
}
