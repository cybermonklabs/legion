package delivery

import "testing"

func (h *longHead) forgetOldName(keepIDs bool, head string) {
	h.t.Helper()
	for _, statement := range []string{
		`update projects set default_repo = 'acme-corp/gadgets' where key = 'GDGT'`,
		`update project_repository_ids set repo = 'acme-corp/gadgets' where project = 'GDGT' and repo = 'acme/gadgets'`,
	} {
		if tag, err := h.pool.Exec(h.ctx, statement); err != nil || tag.RowsAffected() != 1 {
			h.t.Fatalf("%s: %d rows, %v; want 1", statement, tag.RowsAffected(), err)
		}
	}
	if tag, err := h.pool.Exec(h.ctx, `update pull_request_heads set head_sha = $2,
		pull_repository_id = case when $3::boolean then pull_repository_id end,
		pull_request_id = case when $3::boolean then pull_request_id end,
		checked_at = null, attribution_rule = 0
		where repo = 'acme/gadgets' and number = $1`,
		h.number, head, keepIDs); err != nil || tag.RowsAffected() != 1 {
		h.t.Fatalf("leave #%d unread at %s, keep ids %t: %d rows, %v", h.number, head, keepIDs, tag.RowsAffected(), err)
	}
	if n := count(h.t, h.ctx, h.pool, `select count(*) from project_repository_ids where repo = 'acme/gadgets' and repository_id is not null`); n != 0 {
		h.t.Fatalf("%d ids are still recorded for the old name, want none", n)
	}
	if n := count(h.t, h.ctx, h.pool, `select count(*) from delivery_pull_requests where lower(repo) = 'acme/gadgets' and number = $1`, h.number); n != 0 {
		h.t.Fatalf("%d delivery rows are stored for #%d, want none", n, h.number)
	}
}

func TestALongMergedHeadWithNoIDsIsCreditedByItsHeadCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		number  int
		renamed bool
		keepIDs bool
	}{
		{"control: the name kept, no ids", 2421, false, false},
		{"control: renamed, matching ids kept", 2422, true, true},
		{"renamed, no ids", 2423, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := serveLongHead(t, tc.number, 300)
			h.forgetOldName(tc.keepIDs, firstSourceHead(tc.number))
			if tc.renamed {
				h.pull.baseRepo, h.pull.headRepo = "acme-corp/gadgets", "acme-corp/gadgets"
			}
			h.heads()
			h.wantCredited("the first head pass")
			before := h.reads.Load()
			h.heads()
			if got := h.reads.Load() - before; got != 0 {
				t.Errorf("the next head pass made %d reads of #%d, want none", got, h.number)
			}
		})
	}
}
