package api

// openAsk opens an ask.
func openAsk(exec func(string, ...any)) { // allowed: a writer formgate.AskOpeningWriterCensus names
	exec(`INSERT INTO public.asks (id, body, state) VALUES ($1, $2, 'open')`)
}
