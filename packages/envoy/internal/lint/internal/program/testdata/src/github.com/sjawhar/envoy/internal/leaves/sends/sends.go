package sends // want package:`\Q") internal/leaves/sends (declares 4): sends.Field {leaves send error sends.queue.errs}; sends.Local {leaves send error local results}; sends.Named {leaves send error element "first" of sends.queue.byName}}\E$`

// A send of a value that can hold an error is a site whatever its channel, a local one too, since
// another goroutine can receive it; a channel that is an element is named by its constant index,
// so a send moved to another key sends elsewhere. A send of a count is none, so the summary leaves
// Count out.

type queue struct {
	errs   chan error
	byName map[string]chan error
}

func Field(q *queue, err error) { q.errs <- err }

func Local(err error) chan error {
	results := make(chan error, 1)
	results <- err
	return results
}

func Named(q *queue, err error) { q.byName["first"] <- err }

func Count(counts chan int) { counts <- 1 }
