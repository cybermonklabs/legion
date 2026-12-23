package listenerwire

import "testing"

func TestLegionHandoffSubjectIsTheContractsSubject(t *testing.T) {
	for _, tc := range []struct{ project, session, want string }{
		{"legion", "ses_tester", "notifications.legion.legion.agents.ses_tester"},
		{"infra", ">", "notifications.legion.infra.agents.>"},
	} {
		if got := LegionHandoffSubject(tc.project, tc.session); got != tc.want {
			t.Errorf("LegionHandoffSubject(%q, %q) = %q, want %q", tc.project, tc.session, got, tc.want)
		}
	}
}
