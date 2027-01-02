package mergebot_test

import (
	"maps"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const legionMigrations = `{"Cybermonklabs/Legion ": {"dir": "packages/envoy/internal/dispatch/store/migrations", "number": "^\\d{14}_"}}`

func TestMergeBotMigrationSettingParses(t *testing.T) {
	t.Parallel()
	repos := []string{"cybermonklabs/legion", "acme/widgets"}
	for _, row := range []struct {
		name, raw, refusal string
		want               mergebot.Migrations
	}{
		{name: "blank"},
		{name: "spaces only", raw: "  "},
		{name: "legion's value, its name normalized", raw: legionMigrations,
			want: mergebot.Migrations{"cybermonklabs/legion": {Dir: "packages/envoy/internal/dispatch/store/migrations", Number: `^\d{14}_`}}},
		{name: "two repositories", raw: `{"acme/widgets": {"dir": "db", "number": "^\\d+_"}, "cybermonklabs/legion": {"dir": "m", "number": "^v\\d+"}}`,
			want: mergebot.Migrations{"acme/widgets": {Dir: "db", Number: `^\d+_`}, "cybermonklabs/legion": {Dir: "m", Number: `^v\d+`}}},
		{name: "an empty object", raw: "{}", want: mergebot.Migrations{}},
		{name: "a repository the window does not serve", raw: `{"acme/other": {"dir": "db", "number": "^\\d+_"}}`,
			refusal: `entry "acme/other": acme/other is not one of the merge window's repositories`},
		{name: "one repository twice", raw: `{"acme/widgets": {"dir": "db", "number": "^\\d+_"}, "ACME/Widgets": {"dir": "db", "number": "^\\d+_"}}`,
			refusal: `entry "ACME/Widgets": acme/widgets is named twice`},
		{name: "an empty name", raw: `{"": {"dir": "db", "number": "^\\d+_"}}`, refusal: `entry "": want owner/name`},
		{name: "an absolute directory", raw: `{"acme/widgets": {"dir": "/db", "number": "^\\d+_"}}`,
			refusal: `entry "acme/widgets": the directory "/db" must be a clean path relative to the repository root`},
		{name: "a directory out of the repository", raw: `{"acme/widgets": {"dir": "../db", "number": "^\\d+_"}}`,
			refusal: `entry "acme/widgets": the directory "../db"`},
		{name: "no directory", raw: `{"acme/widgets": {"number": "^\\d+_"}}`, refusal: `entry "acme/widgets": the directory ""`},
		{name: "a pattern that does not compile", raw: `{"acme/widgets": {"dir": "db", "number": "(\\d+"}}`,
			refusal: `entry "acme/widgets": the number pattern "(\\d+" is not a Go regular expression`},
		{name: "a pattern that numbers every file alike", raw: `{"acme/widgets": {"dir": "db", "number": "\\d*"}}`,
			refusal: `entry "acme/widgets": the number pattern "\\d*" matches an empty name`},
		{name: "no pattern", raw: `{"acme/widgets": {"dir": "db"}}`, refusal: `entry "acme/widgets": the number pattern "" is empty`},
		{name: "an unknown field", raw: `{"acme/widgets": {"dir": "db", "number": "^\\d+_", "pattern": "x"}}`,
			refusal: `entry "acme/widgets": unknown field "pattern": want a JSON object`},
		{name: "a repeated directory field", raw: `{"acme/widgets": {"dir": "db", "dir": "other", "number": "^\\d+_"}}`,
			refusal: `entry "acme/widgets": field "dir" is named twice`},
		{name: "a repeated number field", raw: `{"acme/widgets": {"dir": "db", "number": "^\\d+_", "number": "^v\\d+"}}`,
			refusal: `entry "acme/widgets": field "number" is named twice`},
		{name: "a second spelling of the number field", raw: `{"acme/widgets": {"dir": "db", "number": "^\\d+_", "Number": "^v\\d+"}}`,
			refusal: `entry "acme/widgets": unknown field "Number": want a JSON object`},
		{name: "a list", raw: `[]`, refusal: `want a JSON object`},
		{name: "the entries form of the other settings", raw: `acme/widgets=db`, refusal: `want a JSON object`},
		{name: "text after the object", raw: `{} {}`, refusal: `nothing after it`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := mergebot.ParseMigrations(row.raw, repos)
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("ParseMigrations(%q) = %v, %v; want %q", row.raw, got, err, row.refusal)
				}
				return
			}
			if err != nil || !maps.Equal(got, row.want) {
				t.Fatalf("ParseMigrations(%q) = %v, %v; want %v", row.raw, got, err, row.want)
			}
		})
	}
}

func TestMergeBotMigrationsCheckWithoutRepos(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, raw, refusal string
	}{
		{name: "blank", raw: " "},
		{name: "legion's value", raw: legionMigrations},
		{name: "no membership prerequisite", raw: `{"acme/other": {"dir": "db", "number": "^\\d+_"}}`},
		{name: "not owner/name", raw: `{"widgets": {"dir": "db", "number": "^\\d+_"}}`, refusal: `entry "widgets": widgets is not a GitHub owner/name`},
		{name: "one repository twice", raw: `{"acme/widgets": {"dir": "db", "number": "^\\d+_"}, "ACME/Widgets": {"dir": "db", "number": "^\\d+_"}}`,
			refusal: `entry "ACME/Widgets": acme/widgets is named twice`},
		{name: "a pattern that does not compile", raw: `{"acme/widgets": {"dir": "db", "number": "(\\d+"}}`, refusal: `entry "acme/widgets": the number pattern`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := mergebot.CheckMigrations(row.raw)
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("CheckMigrations(%q) = %v; want the refusal %q", row.raw, err, row.refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("CheckMigrations(%q) = %v; want no refusal", row.raw, err)
			}
		})
	}
}
