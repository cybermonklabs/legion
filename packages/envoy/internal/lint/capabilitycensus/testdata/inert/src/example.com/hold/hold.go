// Package hold stands in for a package outside the module whose calls answer func values.
package hold

// Keep answers a function that releases v.
func Keep(v any) func() { return func() { _ = v } }

// Releaser is an interface declared outside the module, which a type of the module can implement.
type Releaser interface {
	Hold() func()
}
