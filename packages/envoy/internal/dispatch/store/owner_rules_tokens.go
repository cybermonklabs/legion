package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerManagesPersonalTokens lists, mints, changes and revokes the acting person's own personal
// tokens, and marks the one for which a session asks for an Envoy token, in tables that hold every
// person's tokens and their hashes. Each statement names that person as the owner, and the scopes
// and the projects of a token are checked before the write.
const OwnerManagesPersonalTokens ownerrule.Rule = "manage the acting person's own personal tokens"

// OwnerRevokesAnyPersonalToken revokes one person's personal token, by its id, for an administrator
// of the deployment. The statement names no owner and answers nothing of the row but its id, which
// the caller named, so a token that lists a project the administrator cannot see is revoked too.
const OwnerRevokesAnyPersonalToken ownerrule.Rule = "revoke any person's personal token as an administrator"
