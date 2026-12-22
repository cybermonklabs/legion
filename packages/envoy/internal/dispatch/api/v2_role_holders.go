package api

import (
	"context"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"
)

// v2_role_holders.go names an issue's role holders under /api/v2 and holds the two /api/v2 PUT
// handlers and their shared unchanged-set check. The routes added to /api/v1 before /api/v2's
// change merged (testdata/v1-only-routes.txt) are answered at /api/v2/issues/{key}/role-holder-set,
// a singleton of the issue whose PUT replaces it whole. A singleton that holds a set is named the
// singular of the plural /api/v1 named it by, and -set (the architect's ruling,
// dispatch://INFRA-4071/comment/fa6c9d57-e6a5-462b-8d95-063e5b48b163), so the name is singular, as
// R1.1 of dispatch://INFRA-2946/spec names a singleton, and a reader of the /api/v1 name can tell
// it. role-holder-set keeps the release-before shape, one session per role and no claim, because the
// release before serves it too.
//
// The set by session, with the claim each holder holds its role by and whether that claim works the
// role's step, is a new singleton the release before does not serve,
// /api/v2/issues/{key}/role-holder-session-set (putIssueRoleHolderSessionSet,
// getIssueRoleHolderSessionSet). It is named by the same rule: role-holder-set qualified by the
// session the set is keyed on, singular and -set, distinct from role-holder-set a release-before
// reader already knows. An old server does not serve this route: Dispatch answers a publication sent
// there with its router's 404 NO_ROUTE, which a publisher must read as a wait and retry, not as a
// refusal. Sent instead to the role-holder-set route an old server does serve, a body naming a claim
// loses it in silence (the v2 decode, decode_v2.go, drops a field the shape does not declare) and a body naming two
// sessions of one role is refused a coded 400.

// issueRoleHoldersText is what the role-holder routes' descriptions say of the set they answer.
const issueRoleHoldersText = "holders, Legion's six roles in workflow order and then each other role, a " +
	"role the deployment or the issue's plan defines, by name, [] when no session holds a role"

// issueRoleHolderRevisionText is what the descriptions of the per-role set's routes (/api/v1's
// role-holders and /api/v2's role-holder-set) say of the revision they answer beside the fold
// (issueRoleHolders.Revision).
const issueRoleHolderRevisionText = "revision, the fold's revision: 0 for a fold that no write changed, and " +
	"one more for each write that changed its pairs since, through any route and from any build; while a " +
	"build of Dispatch that rewrites every pair on each write serves beside this one, its write of the " +
	"stored pairs raises the revision by one too"

// putIssueRoleHoldersV2 answers PUT /api/v2/issues/{key}/role-holder-set: the /api/v2 successor of
// the /api/v1 publication, one session per role and no claim, which the release before serves too,
// so its body and answer keep that shape. It maps the body to the by-session entries the write
// stores (no claim, works_step false) with asSetInput, and putIssueRoleHoldersFrom checks it
// unchanged (roleHolderSetUnchanged) and answers the fold. The by-session set, with each holder's
// claim and whether it works the step, is the new route putIssueRoleHolderSessionSet answers, which
// the release before does not serve.
// A body that names expected_revision is never the unchanged no-op: the core compares its revision
// under the issue's owner lock, which the no-op's reads come before.
func (s *server) putIssueRoleHoldersV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := v2Body[issueRoleHoldersInput](r)
	putIssueRoleHoldersFrom(s, w, r, body.asSetInput(), body.ExpectedRevision, v1RoleHolderShape, true)
}

// putIssueRoleHolderSessionSet answers PUT /api/v2/issues/{key}/role-holder-session-set: the
// by-session publication, each pair with the claim it holds the role by and whether that claim
// works the role's step. It is a new /api/v2 singleton the release before does not serve, so a
// publication of a role two sessions hold gets its router's 404 NO_ROUTE from an old server, which
// does not serve the route, and never the coded 400 role-holder-set would answer it. A role is named
// once per session, so two sessions of one role are taken. putIssueRoleHoldersFrom checks its body
// unchanged (roleHolderSetUnchanged) and answers the set by session. It takes no
// expected_revision and answers no revision, since the revision is the fold's
// (issueRoleHolders.Revision): its write raises the revision only where it changes the fold's
// pairs.
func (s *server) putIssueRoleHolderSessionSet(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) || !s.requireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := v2Body[issueRoleHolderSetInput](r)
	putIssueRoleHoldersFrom(s, w, r, body, nil, sessionRoleHolderShape, true)
}

// roleHolderSetUnchanged reports whether a v2 role-holder PUT of sent to key changes nothing.
// The body and its publisher's proof must match the complete by-session set, and the stored
// legacy copy must match that set's fold. Comparing publisher proof lets the daemon establish
// authority over a set that otherwise has not changed.
//
// Both reads run in one REPEATABLE READ read-only transaction, so they answer one snapshot. It is
// rolled back, never committed: a commit runs the request's BeforeCommit step (store/pool.go),
// which marks a keyed request's Idempotency-Key and fails in a read-only transaction. The answer
// comes from the by-session set: its fold for role-holder-set, or the complete set for
// role-holder-session-set (shape.answer).
func roleHolderSetUnchanged[A any](ctx context.Context, s *server, key string, sent issueRoleHolderSetInput, daemonProven bool, shape roleHolderShape[A]) (bool, A, error) {
	var zero A
	tx, err := s.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return false, zero, err
	}
	defer tx.Rollback(ctx)
	storedSession, revision, found, err := readIssueRoleHolderSetRevised(ctx, tx, key)
	if err != nil || !found {
		return false, zero, err
	}
	if !putChangesNothing(sent.sorted(), storedSession.asInput(sent.Actor), noSetterRecorded, "") {
		return false, zero, nil
	}
	if slices.ContainsFunc(storedSession.Holders, func(holder issueRoleHolderSetRecord) bool {
		return holder.daemonProven != daemonProven
	}) {
		return false, zero, nil
	}
	copied, err := readLegacyRoleHolders(ctx, tx, key)
	if err != nil {
		return false, zero, err
	}
	fold := foldRoleHolders(storedSession.Holders)
	if !sameRoleHolders(copied, fold) {
		return false, zero, nil
	}
	return true, shape.answer(storedSession.Issue, revision, fold, storedSession.Holders), nil
}
