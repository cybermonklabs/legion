package store

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerCreatesProject writes a new project, its delivery-rank setting and its event before the viewer can see it.
const OwnerCreatesProject ownerrule.Rule = "create a project before its viewer sees it"

// OwnerManagesProjectAccess permits authorized management without granting an administrator private content access.
const OwnerManagesProjectAccess ownerrule.Rule = "manage a project's access as its owner or administrator"

// OwnerAnswersProjectMembership answers membership for a verified broker account that cannot itself see the project.
const OwnerAnswersProjectMembership ownerrule.Rule = "answer a private project's membership for the broker"

// OwnerReadsProjectRepositories answers repositories to a verified repository reader, independently of its credential's project visibility.
const OwnerReadsProjectRepositories ownerrule.Rule = "read a private project's repositories for the broker"

// OwnerFillsCopiedSources writes the keys of a row that a Going run copies words from, and of the rows that it takes
// them from, before the key fill has reached them. A copy kept without them would stay readable after the project of
// its source became private.
const OwnerFillsCopiedSources ownerrule.Rule = "give the sources of a run's copies their keys"

// OwnerFindsCopiedProjects reads which of the names in a copy are projects. To the caller a hidden project looks like a name
// that no project has, and the copy would lose its protection.
const OwnerFindsCopiedProjects ownerrule.Rule = "find which names in a copy are projects"
