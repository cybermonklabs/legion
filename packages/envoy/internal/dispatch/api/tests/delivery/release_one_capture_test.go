//go:build testhooks

package delivery_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// TestReleaseOneWritesNoMessage drives every writer of a post (postWriters) once on a server whose
// database holds a moved post of each shape, and an audit trigger of the test's own on every row
// that a table of several kinds keeps of a message. Once every delivery intent has settled, no frame
// the listener stand-in or the queue's publisher took is a message.* frame, no event the writers
// appended is a message.* event, and the audit holds no write.
//
// Each comment.created that the writers appended holds the key direct_session_id. The database takes
// one without it as the build before release 1's. An omitempty on the member fails it.
//
// Under -update it writes the frames fixture of cmd/listener before its assertions, so the
// fixture is written from the run whose frames the assertions judge.
func TestReleaseOneWritesNoMessage(t *testing.T) {
	t.Parallel()
	rig := testserver.NewReleaseOneRig(t)
	rig.InstallAudit(t)
	since := rig.NewestEvent(t)
	rig.StartRelay(t)
	for _, writer := range testserver.PostWriters {
		t.Run(writer.Name(), func(t *testing.T) { writer.Drive(t, rig) })
	}
	rig.SettleEveryIntent(t)
	frames := rig.CapturedFrames(t)
	if *apitest.UpdateFixtures {
		rig.WriteFrames(t, frames)
	}
	faults := map[string]int{}
	for _, frame := range frames {
		if strings.HasPrefix(frame.Event.Type, "message.") {
			faults[fmt.Sprintf("%s was sent a %s frame of post %s: release 1 sends every targeted delivery as a comment.* frame",
				frame.To, frame.Event.Type, frame.Post())]++
		}
	}
	for _, event := range rig.MessageEventsAfter(t, since) {
		faults[fmt.Sprintf("the writers appended a %s of %s: release 1 appends no message.* event", event.Kind, event.Post)]++
	}
	if keyless := apitest.CountRows(t, rig.Database, `
		select count(*) from events where id > $1 and type = 'comment.created' and not payload ? 'direct_session_id'`, since); keyless != 0 {
		t.Errorf("the writers appended %d comment.created with no direct_session_id: the database takes such an event as an older server's", keyless)
	}
	for _, write := range rig.Audited(t) {
		faults[fmt.Sprintf("%s of a %s row of message %s (trigger depth %d): release 1 writes no row of a message",
			write.Op, write.Table, write.Post, write.Depth)]++
	}
	for _, fault := range slices.Sorted(maps.Keys(faults)) {
		t.Errorf("%s (%d times)", fault, faults[fault])
	}
}
