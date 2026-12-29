package route

import "testing"

func TestRouteRefusesForgedPrivateListForms(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject, value, want string
	}{
		{"forged-key", "$KV.envoy_private_projects.session.ses_a", "123 committed", "private_list_form"},
		{"forged-value", "$KV.envoy_private_projects.ACME", "public", "private_list_form"},
		{"committed", "$KV.envoy_private_projects.ACME", "123 committed", ""},
		{"synced", "$KV.envoy_private_projects.synced", "2026-12-29T20:57:00Z", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.list("ses_a", "notifications.>")
			v := w.apply(w.message(row.subject, []byte(row.value)))
			if v.Forged != row.want || len(v.Copies) != 0 {
				t.Fatalf("private-list route form: forged=%q copies=%d want=%q", v.Forged, len(v.Copies), row.want)
			}
		})
	}
}
