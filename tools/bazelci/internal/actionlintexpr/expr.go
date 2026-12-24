package actionlintexpr

import "fmt"

type ExprError struct {
	Message string
	Offset  int
	Line    int
	Column  int
}

func (e *ExprError) Error() string {
	return fmt.Sprintf("%d:%d:%d: %s", e.Line, e.Column, e.Offset, e.Message)
}

func (e *ExprError) String() string {
	return e.Error()
}
