package api

// openAskPrepared opens an ask.
func openAskPrepared(exec func(string, ...any)) { // allowed: a writer formgate.AskOpeningWriterCensus names
	exec(`INSERT INTO public.asks (id, body, state) VALUES ($1, $2, 'open')`)
}
