package store

// OwnerRule names one owner operation a request may make (R1 of dispatch://INFRA-7328/spec): a
// read or a write that sees what the request's caller cannot, through AsOwner, AsOwnerIn or
// QueueAsOwner, or a statement that calls one of OwnerLookups. Each route of the API declares the
// rules its handler may run (the API's routeDecl.OwnerRules and routeRow.OwnerRules).
type OwnerRule string
