package outbox

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAPostIsSentOnceAfterItsIssueMovedToAnotherProject: a post that waits keeps the project that it was written in, and
// the sender reads every project.
func TestAPostIsSentOnceAfterItsIssueMovedToAnotherProject(t *testing.T) {
	t.Parallel()
	const session = "s-moved"
	rig := newRelayRig(t, newStandInListener(t, map[string]string{session: answersStored}, nil))
	seedExec(t, rig.database, "another project", `insert into projects (key, name, default_assignee, visibility, owner) values ('CORE', 'Core', 'alice', 'private', 'alice')`)
	comment := rig.mention(t, "Read this after the move.", nil, "session:"+session)
	waiting := requireCommittedIntents(t, rig.database, comment, 1)
	seedExec(t, rig.database, "the move", `update issues set project_key = 'CORE' where key = $1`, relayIssue)

	rig.runRelay(t, nil)

	awaitIntentSettled(t, rig.database, waiting[0].ID)
	rig.requireSentInOrder(t, session, []model.DeliveryIntent{waiting[0]})
}
