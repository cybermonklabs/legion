package api

func writeBroadcast(exec func(string, ...any)) {
	exec(`insert into messages (id, body) select unnest($1::text[]), $2`)
}
