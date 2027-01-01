//go:build testhooks

package store

import (
	"context"
	"testing"
)

func TestTheViewerFunctionsReadTheViewerAndFailClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	request, err := openRequestPool(ctx, system.Pool, asRequestRole, 1)
	if err != nil {
		t.Fatal(err)
	}
	const read = `select to_jsonb(r)::text from (select dispatch_viewer_projects() as projects, dispatch_viewer_open() as open, dispatch_viewer_person() as person, dispatch_viewer_session() as session, dispatch_viewer_project() as project, dispatch_viewer_parties() as parties, dispatch_request_role() as request) r`
	const closed = `{"open": false, "person": null, "parties": [], "project": null, "request": true, "session": null, "projects": []}`
	for i := range 2 {
		var got string
		if err := request.pool.QueryRow(ctx, read).Scan(&got); err != nil || got != closed {
			t.Fatalf("unset settings=%s: %v", got, err)
		}
		if i == 0 {
			viewed := WithViewer(ctx, Viewer{Sees: []string{"A", "B"}, Person: "person@example.com", Session: "s", HeldTo: "B", Open: true})
			const want = `{"open": true, "person": "person@example.com", "parties": ["person:person@example.com"], "project": "B", "request": true, "session": "s", "projects": ["A", "B"]}`
			if err := request.QueryRow(viewed, read).Scan(&got); err != nil || got != want {
				t.Fatalf("viewer settings=%s: %v", got, err)
			}
		}
	}
}
