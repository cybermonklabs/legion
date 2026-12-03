package tables

import (
	"strings"
	"testing"
)

func TestParseBaseline(t *testing.T) {
	known := func(rule string) bool { return rule == "owner" || rule == "place" || rule == "dynamic" }
	t.Run("sort lines and tables", func(t *testing.T) {
		b, err := ParseBaseline(strings.NewReader("# Comment\nplace func Find sites=1 writes=\n\nowner decl put sites=2 writes=z,a\n"), known)
		if err != nil {
			t.Fatal(err)
		}
		const want = "owner decl put sites=2 writes=a,z\nplace func Find sites=1 writes=\n"
		if got := FormatBaseline(b); got != want {
			t.Errorf("FormatBaseline = %q; want %q", got, want)
		}
	})
	for _, bad := range []string{
		"place func Find sites=0 writes=",
		"place func Find sites=-1 writes=",
		"place func Find sites=01 writes=",
		"place func Find sites=2 writes=a,a",
		"place func Find sites=2 writes=a,",
		"owner func Find sites=1 writes=",
		"other func Find sites=2 writes=",
		"place function Find writes=a",
		"place func Find sites=2 writes=\nplace func Find sites=1 writes=a",
	} {
		if _, err := ParseBaseline(strings.NewReader(bad), known); err == nil {
			t.Errorf("accepted malformed baseline %q", bad)
		}
	}
	fn, err := ParseFunctionBaseline(strings.NewReader("owner function touch writes=entries,logs\n"))
	if err != nil || !fn.Allows("touch", "logs") || fn.Allows("different", "logs") || fn.Allows("touch", "other") {
		t.Errorf("SQL-function allowance = %v, %v", fn, err)
	}
}
