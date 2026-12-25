package mergebot_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// The merge bot's modes as the setting that sets them is read (mergebot.ParseModes), like the
// window's queue caps: each entry names one of the window's repositories, its name lowercased as
// the window's list names it, once, with the mode off, print, stage, land or drain:<id>, a drain
// with its own drain id; a blank setting names none, and any other entry is refused, naming it. A
// repository with no entry is off (Modes.Of).
func TestMergeBotModesParse(t *testing.T) {
	t.Parallel()
	repos := []string{"acme/widgets", "acme/gadgets"}
	for _, row := range []struct {
		name, raw string
		want      mergebot.Modes
		refusal   string
	}{
		{name: "blank", raw: " "},
		{name: "print for one repository", raw: " ACME/Widgets = print ", want: mergebot.Modes{"acme/widgets": mergebot.ModePrint}},
		{name: "a mode for each repository", raw: "acme/widgets=print,acme/gadgets=off",
			want: mergebot.Modes{"acme/widgets": mergebot.ModePrint, "acme/gadgets": mergebot.ModeOff}},
		{name: "drain with its drain id", raw: "acme/widgets=drain:rollback-2026.12_25", want: mergebot.Modes{"acme/widgets": mergebot.Drain("rollback-2026.12_25")}},
		{name: "drain with no drain id", raw: "acme/widgets=drain", refusal: drainIDRefusal("acme/widgets=drain")},
		{name: "drain with an empty drain id", raw: "acme/widgets=drain:", refusal: drainIDRefusal("acme/widgets=drain:")},
		{name: "a drain id with a character outside its alphabet", raw: "acme/widgets=drain:roll/back", refusal: drainIDRefusal("acme/widgets=drain:roll/back")},
		{name: "a drain id over 64 characters", raw: "acme/widgets=drain:" + strings.Repeat("d", 65), refusal: drainIDRefusal("acme/widgets=drain:" + strings.Repeat("d", 65))},
		{name: "a mode the bot does not have", raw: "acme/widgets=act",
			refusal: `entry "acme/widgets=act": the mode must be off, print, stage, land or drain:<id>`},
		{name: "a repository the window does not serve", raw: "acme/other=print",
			refusal: `entry "acme/other=print": acme/other is not one of the merge window's repositories`},
		{name: "invalid mode before repository membership", raw: "acme/other=act",
			refusal: `entry "acme/other=act": the mode must be off, print, stage, land or drain:<id>`},
		{name: "repository membership before a later invalid mode", raw: "acme/other=off,acme/widgets=act",
			refusal: `entry "acme/other=off": acme/other is not one of the merge window's repositories`},
		{name: "a repository named twice", raw: "acme/widgets=print,Acme/Widgets=off",
			refusal: `entry "Acme/Widgets=off": acme/widgets is named twice`},
		{name: "an entry with no mode", raw: "acme/widgets",
			refusal: `entry "acme/widgets": want owner/name=<mode>`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			modes, err := mergebot.ParseModes(row.raw, repos)
			if row.refusal != "" {
				if err == nil || err.Error() != row.refusal {
					t.Fatalf("ParseModes(%q) = %v, %v; want the refusal %q", row.raw, modes, err, row.refusal)
				}
				return
			}
			if err != nil || !maps.Equal(modes, row.want) {
				t.Fatalf("ParseModes(%q) = %v, %v; want %v", row.raw, modes, err, row.want)
			}
		})
	}
	modes := mergebot.Modes{"acme/widgets": mergebot.ModePrint, "acme/gadgets": mergebot.ModeOff, "acme/drained": mergebot.Drain("rollback-1")}
	for repo, want := range map[string]string{"acme/widgets": mergebot.ModePrint, "acme/gadgets": mergebot.ModeOff, "acme/drained": mergebot.ModeDrain, "acme/other": mergebot.ModeOff} {
		if got := modes.Of(repo); got != want {
			t.Errorf("Modes.Of(%q) = %q; want %q", repo, got, want)
		}
	}
	for repo, want := range map[string]string{"acme/widgets": "", "acme/drained": "rollback-1", "acme/other": ""} {
		if got := modes.DrainID(repo); got != want {
			t.Errorf("Modes.DrainID(%q) = %q; want %q", repo, got, want)
		}
	}
}

func drainIDRefusal(entry string) string {
	return `entry "` + entry + `": a drain names its own drain id, drain:<id>, of 1 to 64 letters, digits, '.', '_' or '-'`
}

func TestMergeBotModesCheckWithoutRepos(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, raw, refusal string
	}{
		{name: "blank", raw: " "},
		{name: "normalized names", raw: " Acme/Widgets = print , acme/gadgets=off "},
		{name: "no membership prerequisite", raw: "acme/other=print"},
		{name: "managed user", raw: "Mona-cat_octo/Widgets=print"},
		{name: "missing mode after a valid entry", raw: "acme/widgets=print,acme/gadgets",
			refusal: `entry "acme/gadgets": want owner/name=<mode>`},
		{name: "invalid mode after a valid entry", raw: "acme/widgets=print,acme/gadgets=act",
			refusal: `entry "acme/gadgets=act": the mode must be off, print, stage, land or drain:<id>`},
		{name: "duplicate normalized name", raw: "acme/widgets=print,ACME/Widgets=off",
			refusal: `entry "ACME/Widgets=off": acme/widgets is named twice`},
		{name: "not owner/name", raw: "widgets=off",
			refusal: `entry "widgets=off": widgets is not a GitHub owner/name`},
		{name: "three name parts after a valid entry", raw: "acme/widgets=print,a/b/c=off",
			refusal: `entry "a/b/c=off": a/b/c is not a GitHub owner/name`},
		{name: "leading dot", raw: "acme/.github=print",
			refusal: `entry "acme/.github=print": acme/.github is not a GitHub owner/name`},
		{name: "leading hyphen", raw: "acme/-widgets=off",
			refusal: `entry "acme/-widgets=off": acme/-widgets is not a GitHub owner/name`},
		{name: "empty entry", raw: "acme/widgets=print,",
			refusal: `entry "": want owner/name=<mode>`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := mergebot.CheckModes(row.raw)
			if row.refusal != "" {
				if err == nil || err.Error() != row.refusal {
					t.Fatalf("CheckModes(%q) = %v; want the refusal %q", row.raw, err, row.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("CheckModes(%q) = %v; want no refusal", row.raw, err)
			}
		})
	}
}

func TestMergeBotModesAcceptStageAndLand(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{mergebot.ModeStage, mergebot.ModeLand} {
		t.Run(mode, func(t *testing.T) {
			modes, err := mergebot.ParseModes(" ACME/Widgets = "+mode, []string{"acme/widgets"})
			if err != nil || modes.Of("acme/widgets") != mode {
				t.Fatalf("ParseModes = %v, %v; want %s", modes, err, mode)
			}
			bot := mergebot.Bot{Modes: modes}
			if !bot.WantsJudgement("acme/widgets") || bot.WantsJudgement("acme/other") {
				t.Fatal("only the configured active repository must request judgement")
			}
		})
	}
}
