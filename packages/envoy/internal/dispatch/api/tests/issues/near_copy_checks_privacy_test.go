//go:build testhooks

package issues_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func TestAProjectsNearCopyChecksNameNoHiddenAsker(t *testing.T) {
	t.Parallel()
	rig := newShownRosterRig(t)
	ofHidden := rig.Issue(t, apitest.BrokerTestProject, "Filed by the private project's agent", nil)
	ofVisible := rig.Issue(t, apitest.BrokerTestProject, "Filed by the public project's agent", nil)
	for issue, session := range map[string]string{ofHidden: hiddenHolder, ofVisible: visibleHolder} {
		apitest.SeedExec(t, rig.Database, "the asker of the check of "+issue,
			`update near_copy_checks set actor_kind = 'session', actor_id = $2 where issue_key = $1`, issue, session)
	}
	rig.MakePrivate(t)
	path := "/api/v2/projects/" + apitest.BrokerTestProject + "/near-copy-checks"
	if body := rig.read(t, path, apitest.BrokerTestPerson); !strings.Contains(body, hiddenHolder) || !strings.Contains(body, visibleHolder) {
		t.Errorf("a member of %s reads the checks %s, want both askers", apitest.PrivateTestProject, body)
	}
	body := rig.read(t, path, fullOutsider)
	if strings.Contains(body, hiddenHolder) || !strings.Contains(body, `"actor_id":"`+contracts.DispatchHiddenWorkflowActorID+`"`) ||
		!strings.Contains(body, visibleHolder) || !strings.Contains(body, ofHidden) {
		t.Errorf("an outsider reads the checks %s, want both checks and Dispatch in the place of the hidden asker", body)
	}
}
