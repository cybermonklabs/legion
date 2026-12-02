package store

// The SECURITY DEFINER functions of schema public, by their names in pg_proc, each in exactly one
// of two classes (TestEverySecurityDefinerFunctionIsClassed). Such a function runs as the role
// that owns it, the login that owns the tables, so the rows it reads pass no policy of the
// request role: what limits its answer is the policy or the statement that calls it.

// RowSecurityRules are the functions the row-security policies call, directly or through another
// function: the parts of a policy's rule (dispatch_sees_project, dispatch_issue_visible and their
// kin). Every statement of the request role meets them through the policies, so no statement
// names them as an owner operation.
var RowSecurityRules = []string{}

// OwnerLookups are the functions a statement calls to read rows its caller may not see: the
// lookups of migration 20261129182417_owner_lookups, the as-of shadows' readers of an item's events
// at a cut among them, and the search candidates of migration 20261129015910_search_candidates.
// Each is an owner operation, which a statement names by calling dispatch_<name>(.
var OwnerLookups = []string{}
