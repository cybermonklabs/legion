// Package applier stands in for a library outside the module that hands a callback a function of
// its own: Apply's run runs the function it is handed and then each observer the module
// registered (Observe), as ygo's Server.Apply hands its transact.
package applier

var observers []func() error

// Observe registers observe, which each run calls after the function it is handed.
func Observe(observe func() error) { observers = append(observers, observe) }

// Apply runs fn with run, which runs the function it is handed and then each observer, and answers
// the first error; Apply answers fn's.
func Apply(fn func(run func(func() error) error) error) error {
	return fn(func(inner func() error) error {
		if err := inner(); err != nil {
			return err
		}
		for _, observe := range observers {
			if err := observe(); err != nil {
				return err
			}
		}
		return nil
	})
}

// ApplyEach runs fn as Apply does.
func ApplyEach(fn func(run func(func() error) error) error) error { return Apply(fn) }
