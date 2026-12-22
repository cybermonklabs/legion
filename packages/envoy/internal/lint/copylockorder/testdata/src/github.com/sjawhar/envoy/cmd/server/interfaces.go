package main

import "github.com/sjawhar/envoy/internal/dispatch/docs"

// settler and closer each embed pender, which declares Pend. A call of Pend on a settler or a
// closer reaches the types that implement that interface, not every pender: docs.Pender, whose
// Pend takes a pending row, is neither.
type settler interface {
	pender
	Settle() error
}

type closer interface {
	pender
	Close() error
}

// keen is a settler whose Pend takes a pending row; calm is a closer whose Pend takes nothing.
type keen struct{}

func (keen) Pend() error { return docs.MarkPending() }

func (keen) Settle() error { return nil }

type calm struct{}

func (calm) Pend() error { return nil }

func (calm) Close() error { return nil }

var (
	_ settler = keen{}
	_ closer  = calm{}
)

func throughAnEmbeddingInterface(s settler) {
	_ = s.Pend()
	_ = docs.TakeCopyLock() // want `^copylockorder: main\.throughAnEmbeddingInterface calls docs\.TakeCopyLock, which takes the copy lock, after main\.settler\.Pend, which takes a pending row`
}

func throughAnotherEmbeddingInterface(c closer) {
	_ = c.Pend()
	_ = docs.TakeCopyLock() // allowed: no closer takes a pending row in Pend
}

// stasher is implemented by box's instance alone: a generic type has a method set an interface
// can hold only once it is instantiated.
type stasher interface{ Stash() error }

type box[T any] struct{ item T }

func (b *box[T]) Stash() error { return docs.MarkPending() }

var _ stasher = &box[int]{}

func throughAGenericInstance(s stasher) {
	_ = s.Stash()
	_ = docs.TakeCopyLock() // want `^copylockorder: main\.throughAGenericInstance calls docs\.TakeCopyLock, which takes the copy lock, after main\.stasher\.Stash, which takes a pending row`
}
