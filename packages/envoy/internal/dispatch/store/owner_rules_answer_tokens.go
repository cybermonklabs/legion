package store

// OwnerReadsOwnAnswerTokenScopes reads only token IDs and scopes for the acting person's
// tokens named by already-authorized own answers whose recorded attribution has no scopes.
const OwnerReadsOwnAnswerTokenScopes OwnerRule = "read the scopes of own tokens named by visible own answers"

// OwnerReadsOwnAgreementTokenNames reads only token IDs and names for the acting person's
// tokens named by already-authorized own agreement rows, never their asks or answer events.
const OwnerReadsOwnAgreementTokenNames OwnerRule = "read the names of own tokens named by visible own agreements"
