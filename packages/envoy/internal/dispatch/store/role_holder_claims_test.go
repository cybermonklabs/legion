package store

import "testing"

// TestAKeyAloneLeavesARoleHoldersClaim gives the stored holder of a role its key and nothing else, and the claim that its
// session proved stands. The control puts back the trigger that runs for every column, which clears the claim. A save of
// the holder by an earlier build, which names no claim, still clears it.
func TestAKeyAloneLeavesARoleHoldersClaim(t *testing.T) {
	t.Parallel()
	const (
		held    = "modern-claim true true"
		cleared = " false false"
		claim   = `select claim || ' ' || works_step || ' ' || daemon_proven from issue_role_session_holders where issue_key = 'KEYCASE-1'`
		key     = `update issue_role_holders set project_key = project_key where issue_key = 'KEYCASE-1'`
	)
	for _, test := range []struct{ name, trigger, statement, want string }{
		{name: "a key alone", statement: key, want: held},
		{name: "control: a trigger of every column", trigger: `create or replace trigger role_holders_mirror
			after insert or update or delete on issue_role_holders for each row execute function role_holders_mirror()`, statement: key, want: cleared},
		{name: "a save by an earlier build", statement: `update issue_role_holders set recorded_at = now() where issue_key = 'KEYCASE-1'`, want: cleared},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			seedContentProjects(t, database)
			if test.trigger != "" {
				changeRow(t, database, test.trigger)
			}
			changeRow(t, database, `insert into issue_role_holders (issue_key, role, session, recorded_at) values ('KEYCASE-1', 'implementer', 'holder', now() - interval '1 day')`)
			contentExec(t, database, `update issue_role_session_holders set claim = 'modern-claim', works_step = true, daemon_proven = true where issue_key = 'KEYCASE-1'`)
			contentWant(t, database, claim, held)
			contentExec(t, database, test.statement)
			contentWant(t, database, claim, test.want)
		})
	}
}
