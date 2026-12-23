package actionlintexpr

import "fmt"

// ExprError is an error type caused by lexing/parsing expression syntax. For more details, see
// https://docs.github.com/en/actions/learn-github-actions/expressions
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
