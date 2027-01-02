//go:build testhooks

package docs

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestMoveCompactionKeepsArchiveAndTailOnFailure(t *testing.T) {
	t.Parallel()
	for _, check := range []struct {
		name, install, remove, want string
		corruptCheckpoint           bool
		mismatchedState             bool
	}{
		{
			name:              "the archived checkpoint cannot be read",
			corruptCheckpoint: true,
		},
		{
			name:            "the checkpoint reads as a different document",
			mismatchedState: true,
		},
		{
			name: "the checkpoint update affects no row",
			install: `create function refuse_move_checkpoint() returns trigger language plpgsql as $$
				begin return null; end $$;
				create trigger refuse_move_checkpoint before update of move_checkpoint_head on doc_room_state
				for each row execute function refuse_move_checkpoint()`,
			remove: `drop trigger refuse_move_checkpoint on doc_room_state`,
		},
		{
			name: "PostgreSQL rejects the commit after the checkpoint has advanced",
			install: `create function refuse_move_compaction_commit() returns trigger language plpgsql as $$
				begin
					if not exists (select 1 from doc_room_state where artifact_id = old.artifact_id
						and move_checkpoint_head > old.version) then
						raise exception 'the archive did not advance before the fold';
					end if;
					raise exception 'test refuses the compaction commit after checkpoint advance';
				end $$;
				create constraint trigger refuse_move_compaction_commit after delete on doc_updates
				deferrable initially deferred for each row execute function refuse_move_compaction_commit()`,
			remove: `drop trigger refuse_move_compaction_commit on doc_updates`,
			want:   "test refuses the compaction commit after checkpoint advance",
		},
	} {
		t.Run(check.name, func(t *testing.T) {
			database, versioned, room := newHeldCompactionDocument(t)
			ctx := t.Context()
			rows := storedRows(t, database, room)
			if len(rows) != 5 {
				t.Fatalf("the fixture holds %d rows, want five rows with a tail below and above the fold point", len(rows))
			}
			initial, point := rows[0], rows[3].version
			archive := func() moveArchive {
				t.Helper()
				read, err := readMoveArchive(ctx, database.Pool, room)
				if err != nil {
					t.Fatal(err)
				}
				return read
			}
			setCheckpoint := func(checkpoint []byte) {
				t.Helper()
				if _, err := database.Pool.Exec(ctx, `
					update doc_room_state set move_checkpoint = $2, move_checkpoint_head = $3,
						move_generation = generation, move_deletes = 0, move_correspondence = '{}'
					where artifact_id = $1`, room, checkpoint, initial.version); err != nil {
					t.Fatal(err)
				}
			}
			checkpoint := initial.update
			switch {
			case check.corruptCheckpoint:
				checkpoint = []byte{0xff}
			case check.mismatchedState:
				other := newProofHistory(t, 812).write("A sibling document's text.\n")
				var err error
				checkpoint, err = crdt.MergeUpdatesV1(initial.update, other)
				if err != nil {
					t.Fatalf("create a readable checkpoint with extra content: %v", err)
				}
			}
			setCheckpoint(checkpoint)
			before := archive()
			if !before.validAt(before.generation, before.deletes) || *before.head != initial.version ||
				!bytes.Equal(before.checkpoint, checkpoint) || point <= *before.head {
				t.Fatalf("the fixture has archive %+v, want the exact checkpoint at row %d below fold point %d", before, initial.version, point)
			}
			if check.install != "" {
				if _, err := database.Pool.Exec(ctx, check.install); err != nil {
					t.Fatal(err)
				}
			}

			result, err := versioned.compactRoom(ctx, room, tailRule, true)
			requireRowsAsStored(t, database, room, rows)
			if after := archive(); !reflect.DeepEqual(before, after) {
				t.Fatalf("failed compaction changed the checkpoint or its fence from %+v to %+v", before, after)
			}
			if check.want == "" {
				if !errors.Is(err, errMoveArchiveUnavailable) {
					t.Fatalf("the compaction returned %+v, %v, want an unavailable archive error", result, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), check.want) {
				t.Fatalf("the compaction returned %+v, %v, want a late PostgreSQL commit error", result, err)
			}

			if check.corruptCheckpoint || check.mismatchedState {
				setCheckpoint(initial.update)
			}
			if check.remove != "" {
				if _, err := database.Pool.Exec(ctx, check.remove); err != nil {
					t.Fatal(err)
				}
			}
			if result := compactUnderTail(t, versioned, room); result.outcome != compactCompacted || result.deleted != 3 {
				t.Fatalf("the next compaction returned %+v, want exactly three retired rows", result)
			}
			if after := archive(); after.head == nil || *after.head != point || bytes.Equal(after.checkpoint, initial.update) {
				t.Fatalf("the successful compaction stored checkpoint %+v, want a new checkpoint at %d", after, point)
			}
			requireCompactedFrom(t, database, room, rows, point, 0)
		})
	}
}
