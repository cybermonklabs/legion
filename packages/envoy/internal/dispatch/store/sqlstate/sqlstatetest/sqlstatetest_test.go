package sqlstatetest

import (
	"testing"

	"github.com/jackc/pgerrcode"
)

func TestTextNamesSQLStateFindsTheCodeAPrintedErrorNames(t *testing.T) {
	t.Parallel()
	two := "first SQLSTATE " + pgerrcode.UniqueViolation + "; second SQLSTATE " + pgerrcode.QueryCanceled
	for _, tt := range []struct {
		name, text string
		codes      []string
		want       bool
	}{
		{"first of two codes", two, []string{pgerrcode.UniqueViolation}, true},
		{"second of two codes", two, []string{pgerrcode.QueryCanceled}, true},
		{"a list names any one of its codes", two, []string{pgerrcode.UndefinedColumn, pgerrcode.QueryCanceled}, true},
		{"neither code", two, []string{pgerrcode.UndefinedColumn}, false},
		{"a code with no SQLSTATE before it names none", "SQLSTATE: missing; code " + pgerrcode.QueryCanceled, []string{pgerrcode.QueryCanceled}, false},
		{"fewer than five characters", "SQLSTATE " + pgerrcode.QueryCanceled[:4], []string{pgerrcode.QueryCanceled}, false},
		{"no SQLSTATE", "the statement failed", []string{pgerrcode.QueryCanceled}, false},
		{"code prefix of a longer word", "SQLSTATE " + pgerrcode.QueryCanceled + "X", []string{pgerrcode.QueryCanceled}, false},
		{"marker suffix of a longer word", "NOTSQLSTATE " + pgerrcode.QueryCanceled, []string{pgerrcode.QueryCanceled}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := InText(tt.text, tt.codes...); got != tt.want {
				t.Errorf("InText(%q, %q) = %v, want %v", tt.text, tt.codes, got, tt.want)
			}
		})
	}
}
