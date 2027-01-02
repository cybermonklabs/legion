//go:build testhooks

package store

// OwnerReadsRepositoryReferences reads whether any project names a repository, and whether one the
// caller sees does. A repository that only hidden projects name must be told from one no project
// names, and the answer is those two facts, with no project or issue in it. It also reads the name
// that a renamed repository has now, which the caller is judged by and never told.
const OwnerReadsRepositoryReferences OwnerRule = "read whether a hidden project names a repository"
