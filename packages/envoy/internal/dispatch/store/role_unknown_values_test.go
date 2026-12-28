package store

import (
	"context"
	"testing"
)

// TestAValueThatNobodyKnowsCountsAsHidden: the checks allow only values whose meaning the functions know. A later
// migration can allow one more, and until somebody decides what it hides, the policies judge.
func TestAValueThatNobodyKnowsCountsAsHidden(t *testing.T) {
	t.Parallel()
	const facts = `select array[public.dispatch_privacy_active(), public.dispatch_every_search_item_readable(),
		public.dispatch_project_hidden_private('NEW', '{PUB}')]::text`
	for _, c := range []struct {
		name, allow, enter string
		words, earlier     string
		facts              string
	}{
		{
			name:  "a project's visibility",
			allow: `alter table projects drop constraint projects_visibility_check`,
			enter: `update projects set visibility = 'unlisted' where key = 'NEW'`,
			words: nonePrivate, earlier: `not exists (select from public.projects where visibility = 'private')`,
			facts: "{t,f,t}",
		},
		{
			name:  "the state of a project's preparation",
			allow: `alter table project_privacy_preparations drop constraint project_privacy_preparations_state_check`,
			enter: `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
				values ('NEW', 1, 'paused', 'owner@example.com', now())`,
			words: noneToBe, earlier: `newest.state in ('preparing', 'committed')`,
			facts: "{t,f,f}",
		},
		{
			name:  "a person's kind",
			allow: `alter table people drop constraint people_member_kind_check`,
			enter: `insert into people (email, member_kind) values ('guest@example.com', 'guest')`,
			words: noneLimited, earlier: `not exists (select from public.people where member_kind = 'restricted')`,
			facts: "{f,f,f}",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			p := newRoleProof(t)
			plant(t, p.system, "projects", map[string]any{"key": "NEW", "visibility": "public", "owner": "owner@example.com"})
			requireFacts := func(when, want string) {
				t.Helper()
				var got string
				if err := p.system.Pool.QueryRow(context.Background(), facts).Scan(&got); err != nil || got != want {
					t.Errorf("%s, privacy is active, every search item is readable and the project is hidden: %s (%v), want %s", when, got, err, want)
				}
			}
			p.exec(t, c.allow)
			p.require(t, "while each value is known", OpenRole, 2)
			requireFacts("while each value is known", "{f,t,f}")
			p.exec(t, c.enter)
			p.require(t, "with a value that nobody knows", RequestRole, 2)
			p.requireEarlier(t, "with a value that nobody knows", RequestRole)
			requireFacts("with a value that nobody knows", c.facts)
			p.choose(t, c.words, c.earlier)
			p.require(t, "control: with the words that look for the known values", OpenRole, 2)
		})
	}
}
