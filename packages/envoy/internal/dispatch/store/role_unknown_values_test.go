//go:build testhooks

package store

import (
	"context"
	"strings"
	"testing"
)

// TestAValueThatNobodyKnowsCountsAsHidden: the checks allow only values whose meaning the functions know. A later
// migration can allow one more, and until somebody decides what it hides, such a project counts as private and such a
// person as limited. A project alone leaves a request with the open role, so its control is in the other function.
func TestAValueThatNobodyKnowsCountsAsHidden(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, allow, enter, words, earlier string }{
		{
			name:  "a project's visibility",
			allow: `alter table projects drop constraint projects_visibility_check`,
			enter: `update projects set visibility = 'unlisted' where key = 'NEW'`,
			words: `visibility is distinct from 'public'`, earlier: `visibility = 'private'`,
		},
		{
			name:  "the state of a project's preparation",
			allow: `alter table project_privacy_preparations drop constraint project_privacy_preparations_state_check`,
			enter: `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
				values ('NEW', 1, 'paused', 'owner@example.com', now())`,
			words: `newest.state is distinct from 'cancelled'`, earlier: `newest.state in ('preparing', 'committed')`,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := newRoleProof(t)
			plant(t, p.system, "projects", map[string]any{"key": "NEW", "visibility": "public", "owner": "owner@example.com"})
			p.exec(t, c.allow)
			p.requirePrivacyActive(t, "while each value is known", false)
			p.exec(t, c.enter)
			p.requirePrivacyActive(t, "with a value that nobody knows", true)
			p.require(t, "with a value that nobody knows", OpenRole, 2)
			var function string
			if err := p.system.Pool.QueryRow(context.Background(), `select pg_get_functiondef('public.dispatch_privacy_active()'::regprocedure)`).Scan(&function); err != nil || strings.Count(function, c.words) != 1 {
				t.Fatalf("the function does not hold %q once (%v):\n%s", c.words, err, function)
			}
			p.exec(t, strings.Replace(function, c.words, c.earlier, 1))
			p.requirePrivacyActive(t, "control: with the words that look for the known values", false)
		})
	}

	t.Run("a person's kind", func(t *testing.T) {
		t.Parallel()
		p := newRoleProof(t)
		p.exec(t, `alter table people drop constraint people_member_kind_check`)
		p.require(t, "while each value is known", OpenRole, 2)
		p.exec(t, `insert into people (email, member_kind) values ('guest@example.com', 'guest')`)
		p.require(t, "with a value that nobody knows", RequestRole, 2)
		p.requireEarlier(t, "with a value that nobody knows", RequestRole)
		p.requireMayHide(t, "with a value that nobody knows", true)
		p.requirePrivacyActive(t, "with a value that nobody knows", false)
		p.choose(t, noneLimited, `not exists (select from public.people where member_kind = 'restricted')`)
		p.require(t, "control: with the words that look for the known values", OpenRole, 2)
	})
}
