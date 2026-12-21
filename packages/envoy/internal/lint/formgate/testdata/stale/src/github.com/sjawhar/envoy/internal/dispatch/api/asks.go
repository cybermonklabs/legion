package api

func openAskInTry(exec func(string, ...any)) {
	exec(`insert into asks (id, state) values ($1, 'open')`)
}
