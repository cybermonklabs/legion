package ownerrule

// ManagesPersonalTokens lists, mints, changes and revokes the acting person's own personal
// tokens, in tables that hold every person's tokens and their hashes. Each statement names that
// person as the owner, and the scopes and the projects of a token are checked before the write.
const ManagesPersonalTokens Rule = "manage the acting person's own personal tokens"
