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
// No route declares it.
const OwnerReadsSnippetGenerations ownerrule.Rule = "find the cached GitHub files that an event ended"

// OwnerReadsOwnTokens reads the sealed tokens of one person's GitHub connection: the access token, with which GitHub judges a read as that person,
// and the refresh token, in the claim of the refresh that replaces both. Each statement names the verified principal of the person who asks, and no
// answer holds a token.
const OwnerReadsOwnTokens ownerrule.Rule = "read the GitHub tokens of the person who asks"

// OwnerEndsReaderProofs deletes what one person's GitHub account proved, in the transaction that disconnects it.
const OwnerEndsReaderProofs ownerrule.Rule = "delete the proofs of a GitHub account that its person disconnects"
