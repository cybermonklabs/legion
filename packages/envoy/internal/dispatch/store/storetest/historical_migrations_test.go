package storetest

import (
	"io/fs"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/sourcetest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func TestHistoricalMigrationFixturesKeepTheRuleProjectFeaturesPending(t *testing.T) {
	t.Parallel()
	partition, err := sourcetest.RuleProjectMigrationSets(store.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	base, err := pgmigrate.LoadBuilt(partition.Base, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name string
		set  func() (fs.FS, error)
	}{
		{"send request key column", sendRequestKeyColumnSet},
		{"question revisions pending", func() (fs.FS, error) { return questionMapRevisionsSet(false) }},
		{"question revisions first text", func() (fs.FS, error) { return questionMapRevisionsSet(true) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			set, err := row.set()
			if err != nil {
				t.Fatal(err)
			}
			migrations, err := pgmigrate.LoadBuilt(set, "migrations")
			if err != nil {
				t.Fatal(err)
			}
			byVersion := make(map[int]pgmigrate.Migration, len(migrations))
			for _, migration := range migrations {
				byVersion[migration.Version] = migration
			}
			for _, feature := range partition.Features {
				if _, present := byVersion[feature.Version]; present {
					t.Errorf("historical fixture applies feature migration %s", feature.Name)
				}
			}
			for _, migration := range base {
				want := migration.SQL
				keep := true
				switch row.name {
				case "send request key column":
					switch migration.Version {
					case 20261204090404:
						want = sendRequestKeyColumnText
					case 20261206082611, 20261206113030:
						keep = false
					}
				case "question revisions pending":
					switch migration.Version {
					case 20261203165018, 20261203165019, 20261203165020, 20261203165021, 20261203165022,
						20261203165023, 20261203165024, 20261203165025, 20261203165026, 20261203165027,
						20261206023400, 20261206023401, 20261206023402, 20261206023403, 20261211150005:
						keep = false
					}
				case "question revisions first text":
					if migration.Version > 20261203165018 {
						keep = false
					} else if migration.Version == 20261203165018 {
						want = string(questionMapRevisionsFirstText)
					}
				}
				got, present := byVersion[migration.Version]
				if !keep {
					if present {
						t.Errorf("historical fixture applies dependent migration %s", got.Name)
					}
				} else if !present || got.Name != migration.Name || got.SQL != want {
					t.Errorf("historical fixture changed or omitted baseline migration %s", migration.Name)
				}
			}
		})
	}
}
