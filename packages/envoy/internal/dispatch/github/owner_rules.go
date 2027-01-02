package github

import "github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"

// OwnerReadsSnippetAuthority reads the evidence of who may see one repository's cached files: its generation, its visibility and one reader's proof.
// The route first requires a project or an issue that its caller sees to name the repository.
const OwnerReadsSnippetAuthority ownerrule.Rule = "read who may see a repository's cached GitHub files"

// OwnerClaimsSnippetRead takes or gives back the claim that lets one process ask GitHub for a repository, and starts the repository's generation.
const OwnerClaimsSnippetRead ownerrule.Rule = "claim one read of a repository at GitHub"

// OwnerReadsSnippetCache reads one cached file or branch of a repository and records the file's use.
// The route answers its lines only after it has checked the evidence again.
const OwnerReadsSnippetCache ownerrule.Rule = "read one cached GitHub file"

// OwnerPublishesSnippetRead stores what the holder of a live claim read at GitHub, and removes superseded and expired proofs and what is past the cache's bounds.
// What a read learned of who may see the repository counts after its claim was lost too, and ends the repository's evidence where an overlapping read learned otherwise.
// Where the name has passed to another repository, the files stored under it go.
const OwnerPublishesSnippetRead ownerrule.Rule = "store one claimed read of GitHub"

// OwnerReadsSnippetGenerations reads the generations of the repositories that a process holds files of, so that it drops each ended copy.
// A comparison of a commit with a branch reads the generation of its repository too (delivery's stored branch answers), so every route
// declares it (requestkit's everyRouteOwnerRules). A generation says nothing of who may see its repository.
const OwnerReadsSnippetGenerations ownerrule.Rule = "find the cached GitHub files that an event ended"

// OwnerStartsComparedGeneration makes the generation row of a repository that has none, as a claim of a read does
// (OwnerClaimsSnippetRead), and reads its generation. A writer's comparison of a commit with a branch does it just
// before it asks GitHub, so that an authority event after that moment ends the hold of the stored answer
// (delivery's stored branch answers). Every route declares it (requestkit's everyRouteOwnerRules): it writes at most
// one row for each repository, and the row says nothing of who may see the repository.
const OwnerStartsComparedGeneration ownerrule.Rule = "start the generation of a repository that Dispatch compares a commit in"

// OwnerEndsReaderProofs deletes what one person's GitHub account proved, in the transaction that disconnects it.
const OwnerEndsReaderProofs ownerrule.Rule = "delete the proofs of a GitHub account that its person disconnects"
