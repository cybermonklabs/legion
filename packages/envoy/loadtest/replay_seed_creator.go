package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

const replaySeedSchema = 114
const replaySeedDumpSHA256 = "9b0349e48790a80eafe98e3698f999024579020d3cc54289f5d83af037fd6ca0"

func replaySeedCreatorSQL(dumpSHA256 string) (string, error) {
	if dumpSHA256 != replaySeedDumpSHA256 {
		return "", fmt.Errorf("replay fixture preparation refuses seed dump sha256 %q; only the recorded replay seed %s is permitted", dumpSHA256, replaySeedDumpSHA256)
	}
	session := string(jsonBody(sessionActor(replaySeedActorID)).payload)
	person := string(jsonBody(map[string]any{"kind": "user", "id": seedPerson}).payload)
	return fmt.Sprintf(`begin;
lock table projects, events, people in share row exclusive mode;
do $fixture$
declare
	changed bigint;
begin
	if (select max(version) from schema_migrations) is distinct from %d
	   or (select count(*) from projects) <> 1
	   or not exists (select 1 from projects where key = 'LINUX')
	   or not exists (select 1 from issues where project_key = 'LINUX')
	   or (select count(*) from events where type = 'project.created') <> 1
	   or not exists (select 1 from events where type = 'project.created'
	                  and project_key = 'LINUX' and seq = 1 and actor = %s::jsonb) then
		raise exception 'replay fixture preparation refuses: expected migration-114 LINUX fixture with its replay seed session project.created';
	end if;
	update events set actor = %s::jsonb
	where type = 'project.created' and project_key = 'LINUX' and seq = 1 and actor = %s::jsonb;
	get diagnostics changed = row_count;
	if changed <> 1 then
		raise exception 'replay fixture preparation refuses: changed %% project.created events, expected 1', changed;
	end if;
	insert into people (email) values (%s) on conflict (email) do nothing;
end;
$fixture$;
select json_build_object('ran', true, 'seed_dump_sha256', %s,
                         'project', 'LINUX', 'person', %s, 'events_changed', 1);
commit;
`, replaySeedSchema, sqlLiteral(session), sqlLiteral(person), sqlLiteral(session), sqlLiteral(seedPerson), sqlLiteral(dumpSHA256), sqlLiteral(seedPerson)), nil
}

func runReplayCreatorSQL(args []string) error {
	fs := newCommandFlagSet("replay-creator-sql", "-seed-dump-sha256 <verified checksum>",
		"Prints transactional fixture preparation for the recorded replay seed only. Supply the checksum\n"+
			"verified during restoration. Other sources and databases lacking the expected fixture are refused.\n"+
			"Run with psql -qAt -v ON_ERROR_STOP=1 before the first migrate step. Its JSON result records that\n"+
			"preparation ran, the source checksum, the project and person, and the number of events changed.")
	dumpSHA256 := fs.String("seed-dump-sha256", "", "SHA-256 verified against the restored seed dump")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	statement, err := replaySeedCreatorSQL(*dumpSHA256)
	if err != nil {
		return err
	}
	fmt.Print(statement)
	return nil
}

//go:embed replay-*.json
var replaySeedManifests embed.FS

func refuseUnnamedSeed(named fs.FS, m *seedManifest) error {
	files, err := fs.Glob(named, "replay-*.json")
	if err != nil {
		return err
	}
	for _, file := range files {
		raw, err := fs.ReadFile(named, file)
		if err != nil {
			return err
		}
		var ours seedManifest
		if err := json.Unmarshal(raw, &ours); err != nil {
			return fmt.Errorf("the repository's %s is not a replay manifest: %w", file, err)
		}
		if ours.Seed == nil || ours.Seed.DumpSHA256 != m.Seed.DumpSHA256 {
			continue
		}
		for _, fact := range []struct{ name, given, want string }{
			{"creator_event_prepared", seedFact(m.Seed.CreatorEventPrepared), seedFact(ours.Seed.CreatorEventPrepared)},
			{"unindexed_documents", seedFact(m.Seed.UnindexedDocuments), seedFact(ours.Seed.UnindexedDocuments)},
		} {
			if fact.given != fact.want {
				return fmt.Errorf("the manifest's seed.%s is %s, and the repository's %s, which names the same seed, says %s", fact.name, fact.given, file, fact.want)
			}
		}
		return nil
	}
	return fmt.Errorf("no replay manifest of the repository (%s) names the seed dump sha256 %q", strings.Join(files, ", "), m.Seed.DumpSHA256)
}

func seedFact[T any](v *T) string {
	if v == nil {
		return "absent"
	}
	return fmt.Sprint(*v)
}

func runReplaySeedNamed(args []string) error {
	fs := newCommandFlagSet("replay-seed-named", "-manifest <file>",
		"Refuses a replay manifest whose seed.dump_sha256 stands in none of the repository's replay manifests\n"+
			"(replay-*.json beside loadgen's source, which the binary carries), or whose seed.creator_event_prepared\n"+
			"or seed.unindexed_documents is not what the repository's manifest of that seed says.")
	path := fs.String("manifest", "", "the replay manifest whose seed is asked about")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *path == "" {
		return errors.New("-manifest is required")
	}
	m, _, err := readSeedManifest(*path)
	if err != nil {
		return err
	}
	return refuseUnnamedSeed(replaySeedManifests, m)
}
