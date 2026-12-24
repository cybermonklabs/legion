package plantinert

// ReadPage asks for a page through askPage with an ask that refuses nothing.
func ReadPage() error {
	return askPage(func() error { return nil })
}

// AskPage asks for a page through askPage with the ask its caller passes.
func AskPage(ask func() error) error { return askPage(ask) }

// PageRetry answers a literal that hands the ask it is run with on to askPage unchanged, so the
// literal, a value, is the one caller of askPage that passes no function of its own.
func PageRetry() func(ask func() error) error {
	return func(ask func() error) error { return askPage(ask) }
}

// RunPaged runs the literal PageRetry answers through the field Paged keeps it in, as githubapp's
// pagers run delivery's retry, with an ask that refuses nothing.
func RunPaged() error {
	return (&Paged{retry: PageRetry()}).Run()
}

// Paged runs its retry with an ask that refuses nothing.
type Paged struct{ retry func(ask func() error) error }

// Run runs the retry Paged keeps.
func (p *Paged) Run() error { return p.retry(func() error { return nil }) }

func askPage(ask func() error) error {
	return askRetry(func() error { return ask() })
}

func askRetry(ask func() error) error { return ask() }
