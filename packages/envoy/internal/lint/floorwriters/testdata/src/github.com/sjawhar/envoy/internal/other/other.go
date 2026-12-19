// Package other declares a type and a function of a writer's name, outside package docs.
package other

// Store is another package's store.
type Store struct{}

// AppendUpdate is a method of a writer's name on a type of another package.
func (Store) AppendUpdate() error { return nil }

// AppendUpdate is a function of a writer's name.
func AppendUpdate() error { return nil }
