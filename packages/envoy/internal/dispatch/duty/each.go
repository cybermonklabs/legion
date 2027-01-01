package duty

import (
	"fmt"
	"runtime/debug"
)

// Each runs work once for each place from 0 to count-1, all at one time, and returns once every one of
// them has ended. Where one panics, Each then panics in its caller's goroutine, so the caller's
// recovery answers it instead of the process ending. That panic's text holds the place's own value and
// the stack of the line that failed.
func Each(count int, work func(place int)) {
	var running Work
	panicked := make([]error, count)
	for place := range count {
		running.Go(func() {
			defer func() {
				if value := recover(); value != nil {
					panicked[place] = fmt.Errorf("%v\n\n%s", value, debug.Stack())
				}
			}()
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
