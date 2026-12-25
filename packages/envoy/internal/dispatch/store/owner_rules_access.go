package store

// OwnerCreatesProject writes a new project, its delivery-rank setting and its event.
// The request's viewer was resolved before the project existed and cannot pass its policies.
const OwnerCreatesProject OwnerRule = "create a project before its viewer sees it"

// OwnerManagesProjectAccess reads the owner for the route's authorization check and reads or
// changes authorized access records. An administrator may manage a private project without seeing its content.
const OwnerManagesProjectAccess OwnerRule = "manage a project's access as its owner or administrator"

// OwnerReadsSearchRecords applies the search records' reader rule to every project.
// A hidden project must still refuse a record whose filters or omitted projects require it.
const OwnerReadsSearchRecords OwnerRule = "judge search records against every project"

// OwnerAnswersProjectMembership reads the membership answer for a verified access account.
// The broker must learn whether a person sees a private project that the account itself cannot see.
const OwnerAnswersProjectMembership OwnerRule = "answer a private project's membership for the broker"

// OwnerReadsProjectRepositories reads a project's existence and repositories for a verified
// repository reader. The broker needs every repository of a private project that the reader's own
// credential cannot see.
const OwnerReadsProjectRepositories OwnerRule = "read a private project's repositories for the broker"
