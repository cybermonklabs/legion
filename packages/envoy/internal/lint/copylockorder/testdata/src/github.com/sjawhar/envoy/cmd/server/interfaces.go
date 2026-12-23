package main

import "github.com/sjawhar/envoy/internal/dispatch/docs"

type settler interface {
	pender
	Settle() error
}

type closer interface {
	pender
	Close() error
}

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
	_ = docs.TakeCopyLock()
}

type stasher interface{ Stash() error }

type box[T any] struct{ item T }

func (b *box[T]) Stash() error { return docs.MarkPending() }

var _ stasher = &box[int]{}

func throughAGenericInstance(s stasher) {
	_ = s.Stash()
	_ = docs.TakeCopyLock() // want `^copylockorder: main\.throughAGenericInstance calls docs\.TakeCopyLock, which takes the copy lock, after main\.stasher\.Stash, which takes a pending row`
}
