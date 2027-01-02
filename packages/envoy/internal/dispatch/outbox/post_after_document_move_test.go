package outbox

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAPostIsSentOnceAfterItsDocumentMovedToAnotherProject: a post that waits keeps the project that it was written in,
// and the sender reads every project.
func TestAPostIsSentOnceAfterItsDocumentMovedToAnotherProject(t *testing.T) {
	t.Parallel()
	const session = "s-moved"
	rig := newRelayRig(t, newStandInListener(t, map[string]string{session: answersStored}, nil))
	seedExec(t, rig.database, "another project", `insert into projects (key, name, default_assignee, visibility, owner) values ('CORE', 'Core', 'alice', 'private', 'alice')`)
	document := projectDocument(t, rig)
	comment := mentionOn(t, rig, "/api/v1/artifacts/"+document+"/comments", "Read this after the move.", session)
	waiting := requireCommittedIntents(t, rig.database, comment, 1)
	seedExec(t, rig.database, "the move", `update artifacts set project_key = 'CORE' where id = $1`, document)

	rig.runRelay(t, nil)

	awaitIntentSettled(t, rig.database, waiting[0].ID)
	rig.requireSentInOrder(t, session, []model.DeliveryIntent{waiting[0]})
}
