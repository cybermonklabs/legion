package mergebot_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestMergeBotGroupSizesParse(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, raw, refusal string
		modes              mergebot.Modes
		want               mergebot.GroupSizes
	}{
		{name: "blank"},
		{name: "off needs no size", modes: mergebot.Modes{"acme/widgets": mergebot.ModeOff}},
		{name: "explicit size without modes", raw: "acme/widgets=4", want: mergebot.GroupSizes{"acme/widgets": 4}},
		{name: "normalized names and separate sizes", raw: " Acme/Widgets = 4 , acme/gadgets=1 ", modes: mergebot.Modes{"acme/widgets": mergebot.ModePrint}, want: mergebot.GroupSizes{"acme/widgets": 4, "acme/gadgets": 1}},
		{name: "PostgreSQL integer maximum", raw: "acme/widgets=2147483647", modes: mergebot.Modes{"acme/widgets": mergebot.ModePrint}, want: mergebot.GroupSizes{"acme/widgets": 2147483647}},
		{name: "above PostgreSQL integer maximum", raw: "acme/widgets=2147483648", modes: mergebot.Modes{"acme/widgets": mergebot.ModePrint}, refusal: `entry "acme/widgets=2147483648": N must be at most 2147483647`},
		{name: "missing print size", modes: mergebot.Modes{"acme/widgets": mergebot.ModePrint}, refusal: "acme/widgets is in print mode but has no group size N"},
		{name: "unknown repository", raw: "acme/other=4", refusal: `entry "acme/other=4": acme/other is not one of the merge window's repositories`},
		{name: "invalid size before repository membership", raw: "acme/other=0", refusal: `entry "acme/other=0": N must be a whole number of at least 1`},
		{name: "range before repository membership", raw: "acme/other=2147483648", refusal: `entry "acme/other=2147483648": N must be at most 2147483647`},
		{name: "repository membership before a later invalid size", raw: "acme/other=4,acme/widgets=0", refusal: `entry "acme/other=4": acme/other is not one of the merge window's repositories`},
		{name: "duplicate repository", raw: "acme/widgets=4,ACME/Widgets=5", refusal: `entry "ACME/Widgets=5": acme/widgets is named twice`},
		{name: "zero", raw: "acme/widgets=0", refusal: `entry "acme/widgets=0": N must be a whole number of at least 1`},
		{name: "negative", raw: "acme/widgets=-1", refusal: `entry "acme/widgets=-1": N must be a whole number of at least 1`},
		{name: "fraction", raw: "acme/widgets=1.5", refusal: `entry "acme/widgets=1.5": N must be a whole number of at least 1`},
		{name: "overflow", raw: "acme/widgets=999999999999999999999999", refusal: "acme/widgets=999999999999999999999999"},
		{name: "missing value", raw: "acme/widgets", refusal: `entry "acme/widgets": want owner/name=<N>`},
		{name: "empty entry", raw: "acme/widgets=4,", refusal: `entry "": want owner/name=<N>`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := mergebot.ParseGroupSizes(row.raw, []string{"acme/widgets", "acme/gadgets"}, row.modes)
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("ParseGroupSizes(%q) = %v, %v; want %q", row.raw, got, err, row.refusal)
				}
				return
			}
			if err != nil || !maps.Equal(got, row.want) {
				t.Fatalf("ParseGroupSizes(%q) = %v, %v; want %v", row.raw, got, err, row.want)
			}
		})
	}
}

func TestMergeBotGroupSizesCheckWithoutRepos(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, raw, refusal string
	}{
		{name: "no modes prerequisite", raw: " "},
		{name: "normalized names", raw: " Acme/Widgets = 4 , acme/gadgets=1 "},
		{name: "no membership prerequisite", raw: "acme/other=4"},
		{name: "PostgreSQL integer maximum", raw: "acme/widgets=2147483647"},
		{name: "managed user", raw: "Mona-cat_octo/Widgets=4"},
		{name: "missing size after a valid entry", raw: "acme/widgets=4,acme/gadgets",
			refusal: `entry "acme/gadgets": want owner/name=<N>`},
		{name: "zero after a valid entry", raw: "acme/widgets=4,acme/gadgets=0",
			refusal: `entry "acme/gadgets=0": N must be a whole number of at least 1`},
		{name: "negative", raw: "acme/widgets=-1",
			refusal: `entry "acme/widgets=-1": N must be a whole number of at least 1`},
		{name: "fraction", raw: "acme/widgets=1.5",
			refusal: `entry "acme/widgets=1.5": N must be a whole number of at least 1`},
		{name: "overflow", raw: "acme/widgets=999999999999999999999999",
			refusal: `entry "acme/widgets=999999999999999999999999": N must be a whole number of at least 1`},
		{name: "above maximum after a valid entry", raw: "acme/widgets=4,acme/gadgets=2147483648",
			refusal: `entry "acme/gadgets=2147483648": N must be at most 2147483647`},
		{name: "duplicate normalized name", raw: "acme/widgets=4,ACME/Widgets=5",
			refusal: `entry "ACME/Widgets=5": acme/widgets is named twice`},
		{name: "not owner/name", raw: "widgets=4",
			refusal: `entry "widgets=4": widgets is not a GitHub owner/name`},
		{name: "three name parts after a valid entry", raw: "acme/widgets=4,a/b/c=3",
			refusal: `entry "a/b/c=3": a/b/c is not a GitHub owner/name`},
		{name: "leading dot", raw: "acme/.github=4",
			refusal: `entry "acme/.github=4": acme/.github is not a GitHub owner/name`},
		{name: "leading hyphen", raw: "acme/-widgets=4",
			refusal: `entry "acme/-widgets=4": acme/-widgets is not a GitHub owner/name`},
		{name: "empty entry", raw: "acme/widgets=4,",
			refusal: `entry "": want owner/name=<N>`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := mergebot.CheckGroupSizes(row.raw)
			if row.refusal != "" {
				if err == nil || err.Error() != row.refusal {
					t.Fatalf("CheckGroupSizes(%q) = %v; want the refusal %q", row.raw, err, row.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("CheckGroupSizes(%q) = %v; want no refusal", row.raw, err)
			}
		})
	}
}

func TestMergeBotGroupSizesRequireNForStageAndLand(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{mergebot.ModeStage, mergebot.ModeLand} {
		t.Run(mode, func(t *testing.T) {
			modes := mergebot.Modes{"acme/widgets": mode}
			if _, err := mergebot.ParseGroupSizes("", []string{"acme/widgets"}, modes); err == nil {
				t.Fatal("active repository without N was admitted")
			}
			sizes, err := mergebot.ParseGroupSizes("acme/widgets=4", []string{"acme/widgets"}, modes)
			if err != nil || sizes["acme/widgets"] != 4 {
				t.Fatalf("configured N = %v, %v; want 4", sizes, err)
			}
		})
		t.Run(mode+" bound", func(t *testing.T) {
			modes := mergebot.Modes{"acme/widgets": mode}
			// A unit takes a group to N plus half of N: 64 at N = 43, the staging worker's most
			// members, and 66 at N = 44.
			if _, err := mergebot.ParseGroupSizes("acme/widgets=43", []string{"acme/widgets"}, modes); err != nil {
				t.Fatalf("N = 43 refused: %v", err)
			}
			if _, err := mergebot.ParseGroupSizes("acme/widgets=44", []string{"acme/widgets"}, modes); err == nil {
				t.Fatal("N = 44 admitted: a unit's room of N plus half of N passes the staging worker's 64 members")
			}
		})
	}
}

func TestGroupSizeRepositoryMembershipIgnoresBounds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, entry string
		refused     bool
	}{
		{name: "normalized member", entry: " Acme/Widgets = 4 "},
		{name: "member above integer bound", entry: "acme/widgets=2147483648"},
		{name: "member with malformed size", entry: "acme/widgets=not-a-size"},
		{name: "outside repository", entry: "acme/other=2", refused: true},
		{name: "outside repository above integer bound", entry: "acme/other=2147483648", refused: true},
		{name: "outside repository with malformed size", entry: "acme/other=not-a-size", refused: true},
		{name: "missing separator", entry: "acme/widgets", refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := mergebot.CheckGroupSizeRepository(row.entry, []string{"acme/widgets"})
			if (err != nil) != row.refused {
				t.Fatalf("repository membership for %q = %v; want refusal %t", row.entry, err, row.refused)
			}
		})
	}
}
