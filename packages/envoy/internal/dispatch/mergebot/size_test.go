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
		{name: "normalized names and separate sizes", raw: " Acme/Widgets = 4 , acme/gadgets=1 ", modes: mergebot.Modes{"acme/widgets": mergebot.ModePrint}, want: mergebot.GroupSizes{"acme/widgets": 4, "acme/gadgets": 1}},
		{name: "PostgreSQL integer maximum", raw: "acme/widgets=2147483647", modes: mergebot.Modes{"acme/widgets": mergebot.ModePrint}, want: mergebot.GroupSizes{"acme/widgets": 2147483647}},
		{name: "above PostgreSQL integer maximum", raw: "acme/widgets=2147483648", modes: mergebot.Modes{"acme/widgets": mergebot.ModePrint}, refusal: `entry "acme/widgets=2147483648": N must be at most 2147483647`},
		{name: "missing print size", modes: mergebot.Modes{"acme/widgets": mergebot.ModePrint}, refusal: "acme/widgets is in print mode but has no group size N"},
		{name: "unknown repository", raw: "acme/other=4", refusal: `entry "acme/other=4": acme/other is not one of the merge window's repositories`},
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
