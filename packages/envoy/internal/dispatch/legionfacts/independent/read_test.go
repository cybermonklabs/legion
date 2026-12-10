package independent

import "testing"

// A session's title names a role of an issue by the deployment guide's words alone (isIssueRole):
// a deployment's checker is one, as an implementer is, and the sub-owner and a name an issue pod
// uses for itself are none, so a title naming either is no Legion session. The controller's title
// is a Legion session's that names a project and no issue.
func TestTheIndependentReadingTakesTheRolesOfAnIssueTheGuideNames(t *testing.T) {
	for _, tc := range []struct {
		title  string
		want   sessionTitle
		legion bool
	}{
		{"Legion implementer · LEGION-1", sessionTitle{role: "implementer", issue: "LEGION-1"}, true},
		{"Legion checker · LEGION-1", sessionTitle{role: "checker", issue: "LEGION-1"}, true},
		{"Legion sub-owner · LEGION-1", sessionTitle{}, false},
		{"Legion launcher · LEGION-1", sessionTitle{}, false},
		{"Legion controller · LEGION", sessionTitle{role: "controller", controller: true}, true},
	} {
		if got, legion := parseSessionTitle(tc.title); got != tc.want || legion != tc.legion {
			t.Errorf("parseSessionTitle(%q) = %+v, %t; want %+v, %t", tc.title, got, legion, tc.want, tc.legion)
		}
	}
}
