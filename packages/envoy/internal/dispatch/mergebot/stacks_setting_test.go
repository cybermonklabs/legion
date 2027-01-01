package mergebot_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
)

func TestMergeBotStackSettingParses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, raw, refusal string
		want               mergebot.Stacks
	}{
		{name: "blank"},
		{name: "spaces only", raw: "  "},
		{name: "normalized names", raw: " Acme/Widgets , acme/gadgets ", want: mergebot.Stacks{"acme/widgets": true, "acme/gadgets": true}},
		{name: "unknown repository", raw: "acme/other", refusal: `entry "acme/other": acme/other is not one of the merge window's repositories`},
		{name: "duplicate repository", raw: "acme/widgets,ACME/Widgets", refusal: `entry "ACME/Widgets": acme/widgets is named twice`},
		{name: "empty entry", raw: "acme/widgets,", refusal: `entry "": want owner/name`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := mergebot.ParseStacks(row.raw, []string{"acme/widgets", "acme/gadgets"})
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("ParseStacks(%q) = %v, %v; want %q", row.raw, got, err, row.refusal)
				}
				return
			}
			if err != nil || !maps.Equal(got, row.want) {
				t.Fatalf("ParseStacks(%q) = %v, %v; want %v", row.raw, got, err, row.want)
			}
		})
	}
}

func TestMergeBotStacksCheckWithoutRepos(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, raw, refusal string
	}{
		{name: "blank", raw: " "},
		{name: "normalized names", raw: " Acme/Widgets , acme/gadgets "},
		{name: "no membership prerequisite", raw: "acme/other"},
		{name: "duplicate normalized name", raw: "acme/widgets,ACME/Widgets",
			refusal: `entry "ACME/Widgets": acme/widgets is named twice`},
		{name: "not owner/name after a valid entry", raw: "acme/widgets,widgets",
			refusal: `entry "widgets": widgets is not a GitHub owner/name`},
		{name: "three name parts", raw: "a/b/c",
			refusal: `entry "a/b/c": a/b/c is not a GitHub owner/name`},
		{name: "empty entry", raw: "acme/widgets,",
			refusal: `entry "": want owner/name`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := mergebot.CheckStacks(row.raw)
			if row.refusal != "" {
				if err == nil || err.Error() != row.refusal {
					t.Fatalf("CheckStacks(%q) = %v; want the refusal %q", row.raw, err, row.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("CheckStacks(%q) = %v; want no refusal", row.raw, err)
			}
		})
	}
}
