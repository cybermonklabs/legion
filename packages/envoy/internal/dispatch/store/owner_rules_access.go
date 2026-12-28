package store

// OwnerCreatesProject writes a new project, its delivery-rank setting and its event before the viewer can see it.
const OwnerCreatesProject OwnerRule = "create a project before its viewer sees it"

// OwnerManagesProjectAccess permits authorized management without granting an administrator private content access.
const OwnerManagesProjectAccess OwnerRule = "manage a project's access as its owner or administrator"

// OwnerAnswersProjectMembership answers membership for a verified broker account that cannot itself see the project.
const OwnerAnswersProjectMembership OwnerRule = "answer a private project's membership for the broker"

// OwnerReadsProjectRepositories answers repositories to a verified repository reader, independently of its credential's project visibility.
const OwnerReadsProjectRepositories OwnerRule = "read a private project's repositories for the broker"

// OwnerReadsRepositoryReferences reads whether any project names a repository, and whether one the
// caller sees does. A repository that only hidden projects name must be told from one no project
// names, and the answer is those two facts, with no project or issue in it. It also reads the name
// that a renamed repository has now, which the caller is judged by and never told.
const OwnerReadsRepositoryReferences OwnerRule = "read whether a hidden project names a repository"

// OwnerReadsCoveredRepositories lists the repository names of every stored pull request head and
// project default for a caller that proves a service alone. The CI intake must keep the evidence of
// repositories that only private projects use, which such a caller does not see.
const OwnerReadsCoveredRepositories OwnerRule = "list every covered repository for a verified service"
