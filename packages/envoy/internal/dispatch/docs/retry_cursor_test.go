package docs

import (
	"slices"
	"testing"

	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"
)

func TestADeadlockRestoresARoomLoadThatStartedAfterTheCheckpoint(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"still_loading", "started_before_transfer", "started_before_rollback", "replaced_an_earlier_load"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			service := &Service{srv: newRoomServer(websocket.NewServer())}
			cursor := &roomCursor{through: 5, above: []int64{7}}
			ledger := &Ledger{
				service: service,
				order:   []string{"room"},
				live: map[string]*liveWrite{
					"room": {artifactID: "room", point: roomPoint{cursor: cursor}, versions: []persistence.Version{6, 8}},
				},
			}
			if phase == "replaced_an_earlier_load" {
				prior := service.beginRoomLoad("room")
				prior.read(3, nil, admissionRendering{})
			}
			saved := ledger.checkpointCursors()
			load := service.beginRoomLoad("room")
			load.read(5, nil, admissionRendering{})
			load.took(7)
			if phase == "started_before_transfer" {
				load.start(0)
			}
			ledger.takeRoomCursors(&saved)
			if got := cursor.heldThrough(); got != 8 {
				t.Fatalf("the tentative writer cursor is %d, want 8", got)
			}
			if phase == "started_before_rollback" || phase == "replaced_an_earlier_load" {
				load.start(0)
			}
			saved.restore()
			if through, above := cursor.held(); through != 5 || !slices.Equal(above, []int64{7}) {
				t.Fatalf("the rolled-back writer cursor holds %d and %v, want 5 and [7]", through, above)
			}
			instance := load.instance
			if instance == nil {
				if !slices.Equal(load.appended, []int64{7}) {
					t.Fatalf("the load retained aborted versions: %v", load.appended)
				}
				instance = load.start(0)
			}
			if through, above := instance.cursor.held(); through != 5 || !slices.Equal(above, []int64{7}) {
				t.Fatalf("the rolled-back load cursor holds %d and %v, want 5 and [7]", through, above)
			}
			retried := ledger.checkpointCursors()
			ledger.takeRoomCursors(&retried)
			if got := instance.cursor.heldThrough(); got != 8 {
				t.Fatalf("the committed retry's load cursor is %d, want 8", got)
			}
		})
	}
}

func TestARollbackKeepsTheCursorOfAnExistingLoad(t *testing.T) {
	t.Parallel()
	service := &Service{srv: newRoomServer(websocket.NewServer())}
	load := service.beginRoomLoad("room")
	load.read(5, nil, admissionRendering{})
	load.took(7)
	instance := load.start(0)
	ledger := &Ledger{
		service: service,
		order:   []string{"room"},
		live: map[string]*liveWrite{
			"room": {artifactID: "room", point: roomPoint{cursor: &instance.cursor}, versions: []persistence.Version{6, 8}},
		},
	}
	saved := ledger.checkpointCursors()
	ledger.takeRoomCursors(&saved)
	saved.restore()
	if through, above := instance.cursor.held(); through != 5 || !slices.Equal(above, []int64{7}) {
		t.Fatalf("the existing load cursor holds %d and %v, want 5 and [7]", through, above)
	}
	load.took(4)
	load.took(7)
	if through, above := instance.cursor.held(); through != 5 || !slices.Equal(above, []int64{7}) {
		t.Fatalf("old or duplicate versions moved the restored cursor: %d and %v", through, above)
	}
}
