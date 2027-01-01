package onesource_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestTheMarksOfARowNameTheFieldsThatDiffer(t *testing.T) {
	t.Parallel()
	const row = `{"id": "a", "author": {"id": "a-planted-word", "kind": "user"}, "options": [{"label": "one"}, {"label": "two"}], "n": 1.10, "none": null, "empty": []}`
	for _, c := range []struct {
		name, other string
		want        []string
	}{
		{"the same with its keys in another order", `{"empty": [], "none": null, "n": 1.10, "options": [{"label": "one"}, {"label": "two"}], "author": {"kind": "user", "id": "a-planted-word"}, "id": "a"}`, nil},
		{"another author", strings.Replace(row, "a-planted-word", "another", 1), []string{"author.id"}},
		{"a key that is gone", strings.Replace(row, `, "none": null`, "", 1), []string{"none"}},
		{"an empty list for nothing", strings.Replace(row, `"none": null`, `"none": []`, 1), []string{"none"}},
		{"two options in another order", strings.Replace(row, `{"label": "one"}, {"label": "two"}`, `{"label": "two"}, {"label": "one"}`, 1), []string{"options[].label"}},
		{"one more option", strings.Replace(row, `{"label": "two"}`, `{"label": "two"}, {"label": "two"}`, 1), []string{"options[].label"}},
		{"a number with other decimals", strings.Replace(row, "1.10", "1.1", 1), []string{"n"}},
		{"an empty list that is gone", strings.Replace(row, `, "empty": []`, "", 1), []string{"empty"}},
		{"one more object with nothing in it", strings.Replace(row, `"empty": []`, `"empty": [], "more": {}`, 1), []string{"more"}},
		{"another reply, which is compared whole", strings.Replace(row, `"empty": []`, `"empty": [], "replies": [{"body": "one"}]`, 1), []string{"replies"}},
		{"a text for a number", strings.Replace(row, "1.10", `"1.10"`, 1), []string{"n"}},
	} {
		marks := onesource.NewMarks()
		first, err := marks.Fields([]byte(row))
		second, other := marks.Fields([]byte(c.other))
		if err := errors.Join(err, other); err != nil {
			t.Fatal(err)
		}
		differ := marks.Compare("a comment", onesource.Rows{"x": first, "y": first}, onesource.Rows{"x": second, "y": first})
		if len(c.want) == 0 && len(differ) != 0 || len(c.want) > 0 && (len(differ) != 1 || differ[0].ID != "x" || !slices.Equal(differ[0].Fields, c.want)) {
			t.Errorf("%s: %+v; want %q", c.name, differ, c.want)
		}
	}
}

func TestARowOfOneSetAloneIsADifference(t *testing.T) {
	t.Parallel()
	marks := onesource.NewMarks()
	one, err := marks.Fields([]byte(`{"a": 1}`))
	if err != nil {
		t.Fatal(err)
	}
	differ := marks.Compare("a comment", onesource.Rows{"b": one, "gone": one}, onesource.Rows{"b": one, "come": one})
	if len(differ) != 2 || differ[0].ID != "come" || !strings.Contains(differ[0].Fields[0], "second") || differ[1].ID != "gone" || !strings.Contains(differ[1].Fields[0], "first") {
		t.Errorf("the rows of one set alone are %+v", differ)
	}
}

func TestMarksRefuseWhatTheyCannotTellApart(t *testing.T) {
	t.Parallel()
	marks := onesource.NewMarks()
	for _, broken := range []string{"a-planted-word", `{"a": 1} {"b": 2}`, ""} {
		if _, err := marks.Fields([]byte(broken)); err == nil || strings.Contains(err.Error(), "planted") {
			t.Errorf("%q gives %v", broken, err)
		}
	}
	var many strings.Builder
	for i := range 5000 {
		fmt.Fprintf(&many, `, "k%d": 1`, i)
	}
	if _, err := marks.Fields([]byte("{" + many.String()[1:] + "}")); !errors.Is(err, onesource.ErrTooManyFields) {
		t.Errorf("a row with a key for each of 5,000 values gives %v", err)
	}
}
