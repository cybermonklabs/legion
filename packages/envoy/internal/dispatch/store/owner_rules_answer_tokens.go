package store

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/ownerrule"

// OwnerReadsOwnAnswerTokenScopes reads only token IDs and scopes for the acting person's
// tokens named by already-authorized own answers whose recorded attribution has no scopes.
const OwnerReadsOwnAnswerTokenScopes ownerrule.Rule = "read the scopes of own tokens named by visible own answers"

// OwnerReadsOwnAgreementTokenNames reads only token IDs and names for the acting person's
// tokens named by already-authorized own agreement rows, never their asks or answer events.
const OwnerReadsOwnAgreementTokenNames ownerrule.Rule = "read the names of own tokens named by visible own agreements"
