package store

// OwnerManagesPersonalTokens manages only the acting person's own personal-token metadata and
// credentials, which request row security otherwise withholds. Callers retain their acting-person,
// scope and project checks, with project visibility checked before minting and owner and id
// predicates on existing tokens.
const OwnerManagesPersonalTokens OwnerRule = "manage the acting person's own personal tokens"
