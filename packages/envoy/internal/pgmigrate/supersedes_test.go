package pgmigrate

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"
)

func TestASupersedesLine(t *testing.T) {
	t.Parallel()
	const oldName = "0001_landed.up.sql"
	const newName = "0003_new.up.sql"
	const oldSQL = "create table old_shape (id int);\n"
	old := Identity{Name: oldName, Checksum: sha256Hex(oldSQL)}
	line := "-- pgmigrate:supersedes " + old.String()
	newSQL := line + "\nselect 3;\n"
	pair := func(text string) map[string]string {
		return map[string]string{oldName: oldSQL, newName: text}
	}
	coversOld := Covered{Version: 1, Identity: old, Applied: old.Checksum}
	coversNew := Covered{Version: 3, Identity: Identity{Name: newName, Checksum: sha256Hex(newSQL)}, Applied: sha256Hex(newSQL)}
	coversOld.Applied = coversNew.Applied
	t.Run("overlapping accepted texts", func(t *testing.T) {
		shared := sha256Hex("select 9;\n")
		for _, tc := range []struct {
			name, landed, newer string
		}{
			{"L current and N replaced", oldSQL, "-- replaces: " + Identity{Name: newName, Checksum: old.Checksum}.String() + "\n" + newSQL},
			{"both replaced", "-- replaces: " + Identity{Name: oldName, Checksum: shared}.String() + "\n-- replaces: " + old.String() + "\n" + oldSQL,
				"-- replaces: " + Identity{Name: newName, Checksum: shared}.String() + "\n" + newSQL},
			{"L replaced and N current", "-- replaces: " + old.String() + "\n-- replaces: " + Identity{Name: oldName, Checksum: sha256Hex(newSQL)}.String() + "\n" + oldSQL, newSQL},
		} {
			t.Run(tc.name, func(t *testing.T) {
				for loader, load := range map[string]func(fs.FS, string) ([]Migration, error){"Load": Load, "LoadBuilt": LoadBuilt} {
					t.Run(loader, func(t *testing.T) {
						set, err := load(mapFS(map[string]string{oldName: tc.landed, newName: tc.newer}), "migrations")
						if err == nil || set != nil || !strings.Contains(err.Error(), oldName) || !strings.Contains(err.Error(), newName) {
							t.Fatalf("overlapping accepted texts: migrations=%+v error=%v; want refusal naming L and N", set, err)
						}
					})
				}
			})
		}
	})
	for _, tc := range []struct {
		name    string
		files   map[string]string
		badFile string
		badLine int
	}{
		{name: "landed identity", files: pair(newSQL)},
		{name: "replaces identity", files: withFile(pair(newSQL), oldName, "-- replaces: "+old.String()+"\n"+oldSQL+"-- edited comment\n")},
		{name: "replaces renamed identity", files: map[string]string{"0001_renamed.up.sql": "-- replaces: " + old.String() + "\n" + oldSQL, newName: newSQL}},
		{name: "carriage return", files: pair(line + "\r\nselect 3;\n")},
		{name: "after other header comments", files: pair("-- explanation\n" + line + "\nselect 3;\n")},
		{name: "baseline covers both", files: withFile(pair(newSQL), "0004_baseline.up.sql", baselineText([]Covered{coversOld, coversNew}, "select 4;\n"))},
		{name: "unknown name", files: pair(strings.Replace(newSQL, oldName, "0001_absent.up.sql", 1)), badFile: newName, badLine: 1},
		{name: "wrong checksum", files: pair(strings.Replace(newSQL, old.Checksum, strings.Repeat("f", 64), 1)), badFile: newName, badLine: 1},
		{name: "same version", files: map[string]string{oldName: line + "\nselect 1;\n"}, badFile: oldName, badLine: 1},
		{name: "higher version", files: map[string]string{oldName: "-- pgmigrate:supersedes " + newName + " sha256:" + sha256Hex("select 3;\n") + "\nselect 1;\n", newName: "select 3;\n"}, badFile: oldName, badLine: 1},
		{name: "second line", files: pair(line + "\n" + line + "\nselect 3;\n"), badFile: newName, badLine: 2},
		{name: "below first statement", files: pair("select 3;\n" + line + "\n"), badFile: newName, badLine: 2},
		{name: "after statement on same line", files: pair("select 3; " + line + "\n"), badFile: newName, badLine: 1},
		{name: "indented", files: pair(" " + newSQL), badFile: newName, badLine: 1},
		{name: "inside string literal", files: pair("select '\n" + line + "\n';\n"), badFile: newName, badLine: 2},
		{name: "inside dollar literal", files: pair("do $body$\n" + line + "\n$body$;\n"), badFile: newName, badLine: 2},
		{name: "inside block comment", files: pair("/*\n" + line + "\n*/\nselect 3;\n"), badFile: newName, badLine: 2},
		{name: "two superseders", files: withFile(pair(newSQL), "0004_another.up.sql", line+"\nselect 4;\n"), badFile: "0004_another.up.sql", badLine: 1},
		{name: "supersedes chain", files: withFile(pair(newSQL), "0004_another.up.sql", "-- pgmigrate:supersedes "+coversNew.Identity.String()+"\nselect 4;\n"), badFile: "0004_another.up.sql", badLine: 1},
		{name: "baseline cuts the pair", files: withFile(pair(newSQL), "0002_baseline.up.sql", baselineText([]Covered{{Version: 1, Identity: old, Applied: old.Checksum}}, "select 2;\n")), badFile: "0002_baseline.up.sql", badLine: 4},
		{name: "misspelt directive", files: pair(strings.Replace(newSQL, "supersedes", "supercedes", 1)), badFile: newName, badLine: 1},
		{name: "tester mixed case directive", files: pair("-- pgmigrate:Non-Transactional\nselect 3;\n"), badFile: newName, badLine: 1},
		{name: "directive doubled space", files: pair("--  pgmigrate:non-transactional\nselect 3;\n"), badFile: newName, badLine: 1},
		{name: "directive missing space", files: pair("--pgmigrate:non-transactional\nselect 3;\n"), badFile: newName, badLine: 1},
		{name: "directive trailing word", files: pair("-- pgmigrate:non-transactional extra\nselect 3;\n"), badFile: newName, badLine: 1},
		{name: "directive baseline case", files: pair("-- pgmigrate:Baseline\nselect 3;\n"), badFile: newName, badLine: 1},
		{name: "directive baseline trailing word", files: pair("-- pgmigrate:baseline extra\nselect 3;\n"), badFile: newName, badLine: 1},
		{name: "directive from case", files: pair("-- pgmigrate:From " + craftedFrom + "\nselect 3;\n"), badFile: newName, badLine: 1},
		{name: "directive release spacing", files: pair("-- pgmigrate:release\t" + craftedRelease + "\nselect 3;\n"), badFile: newName, badLine: 1},
		{name: "directive covers case", files: pair("-- pgmigrate:Covers " + coversOld.Identity.String() + " applied sha256:" + coversOld.Applied + "\nselect 3;\n"), badFile: newName, badLine: 1},
		{name: "directive timeout trailing word", files: pair("select 3;\n-- pgmigrate:statement-timeout 2s extra\n"), badFile: newName, badLine: 2},
		{name: "unknown directive below statement", files: pair("select 3;\n-- pgmigrate:unknown\n"), badFile: newName, badLine: 2},
		{name: "unknown directive inside literal", files: pair("select '\n-- pgmigrate:unknown\n';\n"), badFile: newName, badLine: 2},
		{name: "bare supersedes comment", files: pair(strings.Replace(newSQL, "pgmigrate:supersedes ", "supersedes: ", 1)), badFile: newName, badLine: 1},
		{name: "bare supersedes below statement", files: pair("select 3;\n-- supersedes: " + old.String() + "\n"), badFile: newName, badLine: 2},
		{name: "bare supersedes inside literal", files: pair("select '\n-- supersedes: " + old.String() + "\n';\n"), badFile: newName, badLine: 2},
		{name: "malformed checksum", files: pair(strings.Replace(newSQL, old.Checksum, "ABC", 1)), badFile: newName, badLine: 1},
		{name: "trailing text", files: pair(line + " extra\nselect 3;\n"), badFile: newName, badLine: 1},
		{name: "bare pgmigrate directive", files: pair("-- pgmigrate:\nselect 3;\n"), badFile: newName, badLine: 1},
		{name: "supersedes missing identity", files: pair("-- pgmigrate:supersedes\nselect 3;\n"), badFile: newName, badLine: 1},
		{name: "inside quoted identifier", files: pair("select \"\n" + line + "\n\";\n"), badFile: newName, badLine: 2},
		{name: "inside continued string", files: pair("select 'a'\n" + line + "\n'b';\n"), badFile: newName, badLine: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for loader, load := range map[string]func(fs.FS, string) ([]Migration, error){"Load": Load, "LoadBuilt": LoadBuilt} {
				t.Run(loader, func(t *testing.T) {
					set, err := load(mapFS(tc.files), "migrations")
					if tc.badFile != "" {
						if err == nil {
							t.Fatalf("accepted invalid supersedes use: %+v", set)
						}
						if set != nil || !strings.Contains(err.Error(), tc.badFile) || !strings.Contains(err.Error(), fmt.Sprintf("line %d", tc.badLine)) {
							t.Fatalf("refusal = %v, migrations = %+v; want no migrations and %s line %d", err, set, tc.badFile, tc.badLine)
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					for _, m := range set {
						if m.Name == newName {
							if m.Supersedes == nil || *m.Supersedes != old {
								t.Fatalf("%s did not resolve the superseded identity %s", m.Name, old)
							}
						}
					}
				})
			}
		})
	}
}
