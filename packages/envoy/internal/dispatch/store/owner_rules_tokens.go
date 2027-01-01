package store

// OwnerManagesPersonalTokens lists, mints, changes and revokes the acting person's own personal
// tokens, in tables that hold every person's tokens and their hashes. Each statement names that
// person as the owner, and the scopes and the projects of a token are checked before the write.
const OwnerManagesPersonalTokens OwnerRule = "manage the acting person's own personal tokens"

// OwnerRechecksPresentingPersonalToken locks the presenting token by hash and any target
// token of the acting person while the guarded credential write is decided.
const OwnerRechecksPresentingPersonalToken OwnerRule = "recheck the presenting personal token before a credential write"
