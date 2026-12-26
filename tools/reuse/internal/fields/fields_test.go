package fields_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/tools/reuse/internal/fields"
)

type speaker interface{ speak() }

type parrot struct{ words []string }

func (parrot) speak() {}

type crate struct {
	Label string
	items []item
	owner map[item]string
	Voice speaker
}

type item struct {
	Name string
	full bool
}

var behind = fields.Behind{reflect.TypeFor[speaker](): reflect.TypeFor[parrot]()}

func packed() crate {
	return crate{
		Label: "a",
		items: []item{{Name: "x"}, {Name: "y", full: true}},
		owner: map[item]string{{Name: "x"}: "me"},
		Voice: parrot{words: []string{"hello"}},
	}
}

func TestOfNamesEveryFieldTheUnexportedOnesIncluded(t *testing.T) {
	t.Parallel()
	want := []string{
		".Label", ".Voice", ".Voice(parrot).words", ".Voice(parrot).words[]",
		".items", ".items[].Name", ".items[].full",
		".owner", ".owner{key}.Name", ".owner{key}.full", ".owner{}",
	}
	if got := fields.Of(reflect.TypeFor[crate](), behind); !slices.Equal(got, want) {
		t.Errorf("Of names\n%q, want\n%q", got, want)
	}
	type opaque struct {
		at    *item
		run   func()
		voice speaker
	}
	want = []string{".at(unknown)", ".run(unknown)", ".voice", ".voice(unknown)"}
	if got := fields.Of(reflect.TypeFor[opaque](), nil); !slices.Equal(got, want) {
		t.Errorf("of a type it cannot read Of names %q, want %q", got, want)
	}
}

func TestBetweenNamesThePlaceWhereTwoValuesDiffer(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*crate)
		want   []string
	}{
		"nothing":               {func(*crate) {}, nil},
		"a string":              {func(c *crate) { c.Label = "b" }, []string{".Label"}},
		"an element's field":    {func(c *crate) { c.items[1].full = false }, []string{".items[1].full"}},
		"two fields":            {func(c *crate) { c.Label, c.items[0].Name = "b", "z" }, []string{".Label", ".items[0].Name"}},
		"an element fewer":      {func(c *crate) { c.items = c.items[1:] }, []string{".items"}},
		"another order":         {func(c *crate) { slices.Reverse(c.items) }, []string{".items"}},
		"one fewer and changed": {func(c *crate) { c.items = []item{{Name: "z"}} }, []string{".items", ".items and its elements"}},
		"a key":                 {func(c *crate) { c.owner = map[item]string{{Name: "x", full: true}: "me"} }, []string{".owner{key}.full"}},
		"an entry's element":    {func(c *crate) { c.owner[item{Name: "x"}] = "you" }, []string{".owner{}"}},
		"no entry":              {func(c *crate) { c.owner = nil }, []string{".owner"}},
		"an empty interface":    {func(c *crate) { c.Voice = nil }, []string{".Voice"}},
		"behind an interface":   {func(c *crate) { c.Voice = parrot{words: []string{"bye"}} }, []string{".Voice(parrot).words[0]"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			changed := packed()
			tc.change(&changed)
			got := fields.Between(packed(), changed, 9)
			if !slices.Equal(got, tc.want) {
				t.Errorf("Between names %q, want %q", got, tc.want)
			}
			if same := fields.Text(packed()) == fields.Text(changed); same != (len(tc.want) == 0) {
				t.Errorf("the two texts are equal=%t, and Between names %q", same, got)
			}
		})
	}
	if got := fields.Field(".items[1].Name"); got != ".items[].Name" {
		t.Errorf("the field of an element's path is %q", got)
	}
}

// TestEditsChangeEveryFieldOfTheTypeAlone holds the edits of one value to giving, for each field
// the type names, one that differs from the value there and nowhere else, and to leaving the value
// as it was.
func TestEditsChangeEveryFieldOfTheTypeAlone(t *testing.T) {
	t.Parallel()
	input, values := packed(), fields.Values{}
	values.Collect(input)
	alone := map[string]bool{}
	for _, edited := range fields.Edits(input, values) {
		at := fields.Between(input, edited, 2)
		if len(at) == 0 {
			t.Errorf("an edit changed nothing: %s", fields.Text(edited))
		}
		if len(at) == 1 {
			alone[fields.Field(at[0])] = true
		}
	}
	for _, path := range fields.Of(reflect.TypeFor[crate](), behind) {
		if !alone[path] {
			t.Errorf("no edit changes %s alone", path)
		}
	}
	if fields.Text(input) != fields.Text(packed()) {
		t.Errorf("the edits changed the value they were made from: %s", fields.Text(input))
	}
}

// TestEditsPutAChangedCopyBesideEachElement holds the edits to leaving the element itself beside
// the copy that differs from it in one field, since a memo that keys two of them as one is seen
// only where both are asked about.
func TestEditsPutAChangedCopyBesideEachElement(t *testing.T) {
	t.Parallel()
	input := packed()
	beside := map[string]bool{}
	for _, edited := range fields.Edits(input, fields.Values{}) {
		for i := 0; i+1 < len(edited.items); i++ {
			if at := fields.Between(edited.items[i], edited.items[i+1], 2); len(edited.items) == 3 && len(at) == 1 {
				beside[at[0]] = true
			}
		}
	}
	if !beside[".Name"] || !beside[".full"] {
		t.Errorf("the elements that stand beside a copy changed in one field alone are changed in %v, want each field", beside)
	}
}

func TestSizesCountsEachListAndMap(t *testing.T) {
	t.Parallel()
	want := map[string][]int{".items": {2}, ".owner": {1}, ".Voice(parrot).words": {1}}
	if got := fields.Sizes(packed()); !reflect.DeepEqual(got, want) {
		t.Errorf("Sizes gives %v, want %v", got, want)
	}
}
