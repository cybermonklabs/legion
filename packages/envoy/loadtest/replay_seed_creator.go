package main

import "fmt"

const replaySeedSchema = 114
const replaySeedDumpSHA256 = "9b0349e48790a80eafe98e3698f999024579020d3cc54289f5d83af037fd6ca0"

// The dump predates replay-seed's person-authored project creation. Preparing only that verified
// fixture lets the migration's own fill choose the same person as the server's project create.
// The caller supplies the checksum it verified while restoring the dump, not an unverified label.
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
