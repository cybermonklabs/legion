package duty

// Each runs work once for each place from 0 to count-1, all at one time, and returns once every one of
// them has ended. Where one panics, Each then panics in its caller's goroutine with the same value, so
// the caller's recovery answers it instead of the process ending.
func Each(count int, work func(place int)) {
	var running Work
	panicked := make([]any, count)
	for place := range count {
		running.Go(func() {
			defer func() { panicked[place] = recover() }()
			work(place)
		})
	}
	running.Wait()
	for _, cause := range panicked {
		if cause != nil {
			panic(cause)
		}
	}
}
