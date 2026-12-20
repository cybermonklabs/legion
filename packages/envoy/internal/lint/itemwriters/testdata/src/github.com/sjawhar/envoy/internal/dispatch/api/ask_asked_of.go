package api

func handAskOn(exec func(string, ...any)) {
	exec(`update asks set asked_of = $2 where id = $1`)
}
