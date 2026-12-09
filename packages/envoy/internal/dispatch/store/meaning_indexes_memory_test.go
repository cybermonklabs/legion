package store

import (
	"context"
	"testing"
)

// Each binary graph builds under meaningIndexMaintenanceWorkMem, and every other index under the
// runner's own, pgmigrate.IndexBuildMaintenanceWorkMem. An event trigger the test installs on its
// own database records, at the end of each CREATE INDEX, the index it made and the
// maintenance_work_mem the build ran under; the test drops the first search index and both graphs
// and builds them again. The search index's build is the control that the trigger reads the
// setting a build ran under: it records the runner's 1GB.
func TestTheBinaryGraphsBuildUnderTheirOwnMaintenanceMemory(t *testing.T) {
	t.Parallel()
	store := dropIndexes(t, openTestStore(t), meaningIndexGroup)
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `
		create table build_memory (index_name text, memory text);
		create function record_build_memory() returns event_trigger language plpgsql as $$
		begin
		  insert into build_memory
		  select object_identity, current_setting('maintenance_work_mem')
		    from pg_event_trigger_ddl_commands() where command_tag = 'CREATE INDEX';
		end $$;
		create event trigger record_build_memory on ddl_command_end when tag in ('CREATE INDEX')
		  execute function record_build_memory();
		drop index `+searchIndexes[0].Name); err != nil {
		t.Fatalf("install the build memory trigger: %v", err)
	}
	t.Cleanup(func() {
		_, _ = store.Pool.Exec(context.Background(), "drop event trigger if exists record_build_memory")
	})
	if _, err := store.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("the build: %v", err)
	}
	rows, err := store.Pool.Query(ctx, `select split_part(index_name, '.', 2), memory from build_memory`)
	if err != nil {
		t.Fatal(err)
	}
	memory := map[string]string{}
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			t.Fatal(err)
		}
		memory[name] = value
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{searchIndexes[0].Name: "1GB"}
	for _, index := range meaningIndexes {
		want[index.Name] = meaningIndexMaintenanceWorkMem
	}
	for name, value := range want {
		if memory[name] != value {
			t.Errorf("%s built under maintenance_work_mem %q; want %q (every build recorded: %v)", name, memory[name], value, memory)
		}
	}
}
