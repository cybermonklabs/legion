package tables

import (
	"slices"
	"strings"
	"testing"
)

func TestParseBaseline(t *testing.T) {
	known := func(rule string) bool { return rule == "owner" || rule == "place" || rule == "dynamic" }
	t.Run("sort lines and tables", func(t *testing.T) {
		b, err := ParseBaselineFile("api.txt", strings.NewReader("# Comment\nplace func Find sites=1 writes=\n\nowner decl put sites=2 writes=z,a\n"), known)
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
		if _, err := ParseBaselineFile("api.txt", strings.NewReader(bad), known); err == nil {
			t.Errorf("accepted malformed baseline %q", bad)
		}
	}
	fn, err := ParseBaselineFile(FunctionBaselineFile, strings.NewReader("owner function touch writes=entries,logs\n"), nil)
	touch := fn[BaselineKey{Rule: "owner", Holder: Holder{Kind: "function", Name: "touch"}}].Writes
	different := fn[BaselineKey{Rule: "owner", Holder: Holder{Kind: "function", Name: "different"}}].Writes
	if err != nil || !slices.Contains(touch, "logs") || slices.Contains(different, "logs") || slices.Contains(touch, "other") {
		t.Errorf("SQL-function allowance = %v, %v", fn, err)
	}
}
