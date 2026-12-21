package store

// INFRA-7437 throwaway, never committed: reports each owner-lock take, for the real documents'
// owner-lock hold rows.
var ZZOwnerLocked func(owners []Owner)
