package store

import (
	"context"
	"strconv"
	"strings"
	"testing"
)

// Each binary graph builds under the memory its own rows need (meaningGraphBuildMemoryOf), and
// every other index under the runner's own, pgmigrate.IndexBuildMaintenanceWorkMem. An event
// trigger the test installs on its own database records, at the end of each CREATE INDEX, the
// index it made and the maintenance_work_mem the build ran under. The database holds 40 comment
// windows and 60 document windows with a vector, beside 30 document windows with none and 20
// issue rows, which neither graph holds. The test drops the first search index and both graphs
// and builds them under a meaning group whose rows cost 32 MiB each (meaningGraphBuildMemoryOf's
// elementBytes), so each graph's count sizes a build above the runner's 1 GB and of its own:
// 1920 MB for the comment windows and 2880 MB for the document windows, which a count of the
// rows without a vector or of another kind would not give. The search index's build is the
// control that the trigger reads the setting a build ran under: it records the runner's 1 GB.
// Then it drops both graphs again and builds them as BuildSearchIndexes does, at
// meaningGraphElementBytes, where so few rows take the floor, 1 GB.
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
	for _, rows := range []struct {
		kind, label string
		count       int
		vectors     bool
	}{
		{"comment_block", "vector", 40, true},
		{"document_block", "vector", 60, true},
		{"document_block", "none", 30, false},
		{"issue", "vector", 20, true},
	} {
		if _, err := store.Pool.Exec(ctx, `
			insert into embeddings (kind, id, text_snapshot, content_hash, model, embedding)
			select $1, $1 || '/' || $4 || '/' || n, 'a window', md5(n::text), 'memory-test',
			       case when $3::boolean then (select array_agg(random() - 0.5 + 0 * g + 0 * n)::vector(1536) from generate_series(1, 1536) g) end
			  from generate_series(1, $2) n`, rows.kind, rows.count, rows.vectors, rows.label); err != nil {
			t.Fatalf("write %d %s rows: %v", rows.count, rows.kind, err)
		}
	}
	recorded := func(t *testing.T) map[string]int64 {
		t.Helper()
		rows, err := store.Pool.Query(ctx, `select split_part(index_name, '.', 2), pg_size_bytes(memory) from build_memory`)
		if err != nil {
			t.Fatal(err)
		}
		memory := map[string]int64{}
		for rows.Next() {
			var name string
			var bytes int64
			if err := rows.Scan(&name, &bytes); err != nil {
				t.Fatal(err)
			}
			memory[name] = bytes
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Pool.Exec(ctx, `truncate build_memory`); err != nil {
			t.Fatal(err)
		}
		return memory
	}
	requireBuiltUnder := func(t *testing.T, memory map[string]int64, want map[string]int64) {
		t.Helper()
		if len(memory) != len(want) {
			t.Errorf("the trigger recorded %d builds, %v; want %d", len(memory), memory, len(want))
		}
		for name, bytes := range want {
			if memory[name] != bytes {
				t.Errorf("%s built under maintenance_work_mem of %d bytes; want %d (every build recorded: %v)", name, memory[name], bytes, memory)
			}
		}
	}
	const scaled = 32 << 20
	sized := meaningIndexGroup
	sized.buildMemory = meaningGraphBuildMemoryOf(scaled)
	if _, err := store.buildSearchIndexGroups(ctx, []searchIndexGroup{keywordIndexGroup, sized}); err != nil {
		t.Fatalf("the build: %v", err)
	}
	requireBuiltUnder(t, recorded(t), map[string]int64{
		searchIndexes[0].Name:               1 << 30,
		"embeddings_hamming_comment_block":  1920 << 20,
		"embeddings_hamming_document_block": 2880 << 20,
	})

	dropIndexes(t, store, meaningIndexGroup)
	if _, err := store.BuildSearchIndexes(ctx); err != nil {
		t.Fatalf("the build at meaningGraphElementBytes: %v", err)
	}
	requireBuiltUnder(t, recorded(t), map[string]int64{
		"embeddings_hamming_comment_block":  meaningGraphMemoryFloor,
		"embeddings_hamming_document_block": meaningGraphMemoryFloor,
	})
}

// meaningGraphBuildMemory gives a binary graph of production's size the memory to build in memory
// at the measured rate, meaningGraphElementBytes a row, with half as much again to spare, and no
// less than the runner's 1 GB and no more than the ceiling, 8 GB. For production's 1.06 million
// comment windows and 2.68 million document windows that is 1376 MB and 3478 MB. The control is
// the fixed 2 GB this sizing replaced, which the same check finds too small for the document
// windows, whose graph then went on building on disk.
func TestTheBinaryGraphsBuildMemoryHoldsTheirRows(t *testing.T) {
	t.Parallel()
	bytesOf := func(t *testing.T, memory string) int64 {
		t.Helper()
		megabytes, err := strconv.ParseInt(strings.TrimSuffix(memory, "MB"), 10, 64)
		if err != nil || !strings.HasSuffix(memory, "MB") {
			t.Fatalf("the memory %q is no whole number of megabytes", memory)
		}
		return megabytes << 20
	}
	// holds is whether memory builds rows rows in memory at the measured rate, with the headroom
	// where the ceiling leaves room for it.
	holds := func(memory, rows int64) bool {
		return memory >= min(rows*meaningGraphElementBytes*3/2, meaningGraphMemoryCeiling)
	}
	for _, row := range []struct {
		rows int64
		want string
	}{
		{0, "1024MB"},
		{100, "1024MB"},
		{1_060_000, "1376MB"},
		{2_680_000, "3478MB"},
		{10_000_000, "8192MB"},
	} {
		memory := meaningGraphBuildMemory(row.rows, meaningGraphElementBytes)
		bytes := bytesOf(t, memory)
		if memory != row.want || !holds(bytes, row.rows) || bytes < meaningGraphMemoryFloor || bytes > meaningGraphMemoryCeiling {
			t.Errorf("a graph of %d rows builds under %s; want %s, at least the rows' %d bytes and a half and within %d to %d bytes",
				row.rows, memory, row.want, row.rows*meaningGraphElementBytes, int64(meaningGraphMemoryFloor), int64(meaningGraphMemoryCeiling))
		}
	}
	if fixed := bytesOf(t, "2048MB"); holds(fixed, 2_680_000) || fixed >= 2_680_000*meaningGraphElementBytes {
		t.Errorf("the control, the fixed 2 GB, holds production's 2.68 million document windows; the check could not fail")
	}
}
