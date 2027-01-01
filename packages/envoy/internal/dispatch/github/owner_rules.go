package github

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"

// OwnerReadsSnippetAuthority reads the evidence of who may see one repository's cached files: its generation, its visibility and one reader's proof.
// The route first requires a project or an issue that its caller sees to name the repository.
const OwnerReadsSnippetAuthority store.OwnerRule = "read who may see a repository's cached GitHub files"

// OwnerClaimsSnippetRead takes or gives back the claim that lets one process ask GitHub for a repository, and starts the repository's generation.
const OwnerClaimsSnippetRead store.OwnerRule = "claim one read of a repository at GitHub"

// OwnerReadsSnippetCache reads one cached file or branch of a repository and records the file's use.
// The route answers its lines only after it has checked the evidence again.
const OwnerReadsSnippetCache store.OwnerRule = "read one cached GitHub file"

// OwnerPublishesSnippetRead stores what the holder of a live claim read at GitHub, and removes superseded and expired proofs and what is past the cache's bounds.
const OwnerPublishesSnippetRead store.OwnerRule = "store one claimed read of GitHub"

// OwnerReadsSnippetGenerations reads the generations of the repositories that a process holds files of, so that it drops each ended copy.
// No route declares it.
const OwnerReadsSnippetGenerations store.OwnerRule = "find the cached GitHub files that an event ended"

// OwnerEndsReaderProofs deletes what one person's GitHub account proved, in the transaction that disconnects it.
const OwnerEndsReaderProofs store.OwnerRule = "delete the proofs of a GitHub account that its person disconnects"
