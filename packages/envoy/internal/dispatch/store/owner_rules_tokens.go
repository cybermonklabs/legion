package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

const OwnerManagesPersonalTokens = ownerrule.ManagesPersonalTokens

// OwnerRevokesAnyPersonalToken revokes one person's personal token, by its id, for an administrator
// of the deployment. The statement names no owner and answers nothing of the row but its id, which
// the caller named, so a token that lists a project the administrator cannot see is revoked too.
const OwnerRevokesAnyPersonalToken ownerrule.Rule = "revoke any person's personal token as an administrator"
