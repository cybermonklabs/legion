// Package duty stands in for the server's background work counter and its duty_holds hold.
package duty

// Work runs what it is handed on a goroutine of its own.
type Work struct{}

// Go runs f on a goroutine of its own.
func (w *Work) Go(f func()) bool {
	go f()
	return true
}
