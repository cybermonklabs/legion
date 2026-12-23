package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/eventidtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// migrationEventIDOffences reads a whole migration with PostgreSQL's parser. Each offence names the
// migration and the line of the call, or of the statement that holds it (a routine's body, an
// EXECUTE the parser reads), with that statement's text. A sequence call that draws no event id
// (eventidtest.Finding.Safe: store.LatestEventID's pg_catalog.currval read, a nextval or setval of
// one plain literal naming another sequence) is no offence.
func migrationEventIDOffences(path, sql string) []string {
	analysis, err := eventidtest.Analyze(sql)
	if err != nil {
		return []string{path + ": cannot parse SQL: " + err.Error()}
	}
	var offences []string
	for _, finding := range analysis.Findings {
		at := fmt.Sprintf("%s:%d: ", path, 1+strings.Count(sql[:min(max(finding.Location, 0), len(sql))], "\n"))
		switch finding.Kind {
		case eventidtest.SequenceCall:
			if finding.Safe {
				continue
			}
			offences = append(offences, at+"calls "+finding.Name+" outside the broker's event insert path: "+finding.Statement)
		case eventidtest.SequenceFunctionNamed:
			offences = append(offences, at+"names "+finding.Name+", where no call shows the sequence it draws from: "+finding.Statement)
		case eventidtest.TextReadingSetting:
			offences = append(offences, at+"may set a setting under which PostgreSQL reads SQL text otherwise than this guard ("+finding.Name+"): "+finding.Statement)
		case eventidtest.SequenceAlter:
			offences = append(offences, at+"may change the events id sequence or default ("+finding.Name+"): "+finding.Statement)
		case eventidtest.DynamicSQL:
			offences = append(offences, at+"runs SQL a static guard cannot read ("+finding.Name+"): "+finding.Statement)
		default:
			offences = append(offences, at+string(finding.Kind)+": "+finding.Statement)
		}
	}
	return offences
}

// TestNoMigrationDrawsAnEventIDOutsideTheInsertDefault refuses, in the SQL of each migration of the
// set the store runs (pgmigrate.LoadBuilt), what events/horizon.go's coverage statement lists for
// it. A baseline is left out, as the statement says: the store runs it only where the version table
// records nothing, and the files it covers, which this guard reads, built what it holds. A
// migration can define a function, view or trigger that draws an id before an event writer holds
// RowExclusiveLock on events, so each migration is parsed whole, with the routine bodies and
// constant query strings eventidtest.Analyze reads.
func TestNoMigrationDrawsAnEventIDOutsideTheInsertDefault(t *testing.T) {
	t.Parallel()
	migrations, err := pgmigrate.LoadBuilt(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the set the store runs: %v", err)
	}
	var offences []string
	read := 0
	for _, migration := range migrations {
		if migration.Baseline != nil {
			continue
		}
		read++
		offences = append(offences, migrationEventIDOffences(migration.Name, migration.SQL)...)
	}
	if read == 0 {
		t.Fatal("read no migration: this guard would pass by seeing nothing")
	}
	if len(offences) > 0 {
		t.Fatalf("a migration draws an event id or runs unreadable SQL:\n\t%s\n"+
			"Let the insert's default draw every event id (events.Broker.Append): the safe horizon dates a "+
			"writer by the RowExclusiveLock its insert takes before the default draws (events/horizon.go), "+
			"and an id drawn any other way is held where the lock table cannot show it. Change a setting only "+
			"by its literal name, and never %s: this guard reads SQL text under PostgreSQL's default settings.",
			strings.Join(offences, "\n\t"), textReadingSettingNames())
	}
	t.Logf("read %d migrations", read)
}

// textReadingSettingNames lists eventidtest.TextReadingSettings as a sentence does: "a, b or c".
func textReadingSettingNames() string {
	names := eventidtest.TextReadingSettings
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}
