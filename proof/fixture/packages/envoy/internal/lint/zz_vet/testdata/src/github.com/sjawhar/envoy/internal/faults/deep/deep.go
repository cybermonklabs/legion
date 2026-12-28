package deep

import "fmt"

type Logger struct{}

func (Logger) Logf(format string, args ...any) string { return fmt.Sprintf(format, args...) }

type hidden struct{}

func (*hidden) Hiddenf(format string, args ...any) string { return fmt.Sprintf(format, args...) }

func Hidden() *hidden { return &hidden{} }

type Generic[T any] struct{ V T }

func (Generic[T]) Genf(format string, args ...any) string { return fmt.Sprintf(format, args...) }

type Alias = Logger

type Zed interface {
	Logf(format string, args ...any) string
}

// Outer comes before Zed, so the path of Logf starts at it.
type Outer interface{ Zed }

var _ Zed = Logger{}

var _ Outer = Logger{}

func NewZed() Zed { return Logger{} }
