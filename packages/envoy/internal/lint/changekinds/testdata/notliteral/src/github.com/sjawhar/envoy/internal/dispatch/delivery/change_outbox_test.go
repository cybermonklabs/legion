package delivery

import "testing"

func kindsOf() []string { return []string{ChangeKindRun} }

var changeKinds = kindsOf() // want `^changekinds: changeKinds is no composite literal, so the rule cannot read the kinds it names$`

func TestEveryChangeKindIsAdmittedByTheChangeLog(t *testing.T) {
	if len(changeKinds) == 0 {
		t.Fatal("no kinds")
	}
}
