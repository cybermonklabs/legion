package api

func editMessageAs(exec func(string, ...any)) {
	exec(`update messages set body = $2 where id = $1`)
}
