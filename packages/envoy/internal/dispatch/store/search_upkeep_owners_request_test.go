//go:build testhooks

package store

import "testing"

func TestTheIssueClassesAnswerARequestTheIssuesItsViewerSees(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	execFixture(t, t.Context(), database, "seed issues of a seen and a hidden project", checkScopeSeed)
	request, err := openRequestPoolAtItsShare(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	viewer := WithViewer(t.Context(), Viewer{Person: "writer@example.com", Sees: []string{"SEEN"}})
	for _, rights := range []struct{ name, runsAs, want string }{
		{"as released", "", "SEEN-1 SEEN-2"},
		{"control: with its owner's rights", "security definer", "HIDDEN-1 SEEN-1 SEEN-2"},
	} {
		t.Run(rights.name, func(t *testing.T) {
			if rights.runsAs != "" {
				execFixture(t, t.Context(), database, "change the function's rights", `alter function public.search_upkeep_issue_classes(text[]) `+rights.runsAs)
			}
			for _, keys := range []string{`null`, `array['HIDDEN-1', 'SEEN-1', 'SEEN-2']`} {
				var got string
				if err := request.QueryRow(viewer, `select coalesce(string_agg(key, ' ' order by key), '') from public.search_upkeep_issue_classes(`+keys+`)`).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != rights.want {
					t.Errorf("asked for %s, a request whose viewer sees SEEN gets %q, want %q", keys, got, rights.want)
				}
			}
		})
	}
}
