package api

func insertSessionReply(exec func(string, ...any)) {
	exec(`insert into messages (id, body) values ($1, $2)`)
}
