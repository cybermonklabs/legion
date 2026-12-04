package api

// v2_role_holders.go names an issue's role holders under /api/v2. The routes added to
// /api/v1 before /api/v2's change merged (testdata/v1-only-routes.txt) are answered at
// /api/v2/issues/{key}/role-holder-set, a singleton of the issue whose PUT replaces it whole. A
// singleton that holds a set is named the singular of the plural /api/v1 named it by, and -set
// (the architect's ruling, dispatch://INFRA-4071/comment/fa6c9d57-e6a5-462b-8d95-063e5b48b163),
// so the name is singular, as R1.1 of dispatch://INFRA-2946/spec names a singleton, and a reader
// of the /api/v1 name can tell it. role-holder-set keeps the release-before shape, one session per
// role and no claim, because the release before serves it too; its handler and the v1-shaped set
// it reads and writes live in issue_role_holders.go.
//
// The set by session, with the claim each holder holds its role by and whether that claim works
// the role's step, is a new singleton the release before does not serve,
// /api/v2/issues/{key}/role-holder-session-set (putIssueRoleHolderSessionSet,
// getIssueRoleHolderSessionSet). It is named by the same rule: role-holder-set qualified by the
// session the set is keyed on, singular and -set, distinct from role-holder-set a release-before
// reader already knows. An old server does not serve the route, so a publication there of a role
// two sessions hold reaches it as its router's 404 NO_ROUTE, a wait, rather than a coded 400 that
// the old role-holder-set handler would answer the claim members or two sessions of one role with.

// issueRoleHoldersText is what the role-holder routes' descriptions say of the set they answer.
const issueRoleHoldersText = "holders, Legion's six roles in workflow order and then each role the " +
	"deployment defines by name, [] when no session holds a role"
