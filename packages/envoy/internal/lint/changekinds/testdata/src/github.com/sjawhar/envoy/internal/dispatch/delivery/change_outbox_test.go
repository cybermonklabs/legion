package delivery

import "testing"

// ChangeKindTest is a test file's constant, which the rule does not read as a kind.
const ChangeKindTest = "test" // allowed: a test file's constant is no kind of the package's source

var changeKinds = []string{
	ChangeKindPullRequest, ChangeKindRun, ChangeKindIssueFacts, ChangeKindIssueFilings,
	ChangeKindJoined, ChangeKindCopy, ChangeKindRepeat,
	"settings",         // want `^changekinds: an entry of changeKinds that is no identifier of a ChangeKind constant of the package's non-test files: name each kind of change by its constant$`
	RunKindDeploy,      // want `^changekinds: an entry of changeKinds that is no identifier of a ChangeKind constant`
	ChangeKindTest,     // want `^changekinds: an entry of changeKinds that is no identifier of a ChangeKind constant`
	ChangeKindVariable, // want `^changekinds: an entry of changeKinds that is no identifier of a ChangeKind constant`
}

func TestEveryChangeKindIsAdmittedByTheChangeLog(t *testing.T) {
	if len(changeKinds) == 0 || localKind() == "" {
		t.Fatal("no kinds")
	}
}
