package store

// OwnerReadsGitHubSnippetAuthority reads one admitted repository's generation, visibility and
// exact reader-key proof. It grants no repository admission or authority to release file bytes.
const OwnerReadsGitHubSnippetAuthority OwnerRule = "read an admitted GitHub snippet's authority evidence"

// OwnerClaimsGitHubSnippetRead creates a repository generation and takes or releases one finite
// read claim, preserving claimant and lease predicates without granting GitHub content access.
const OwnerClaimsGitHubSnippetRead OwnerRule = "take or release an admitted GitHub snippet's read claim"

// OwnerReadsGitHubSnippetCache reads exact repository, commit and path bytes or a fresh blob
// resolution after naming admission. The caller must recheck authority before releasing bytes.
const OwnerReadsGitHubSnippetCache OwnerRule = "read an admitted GitHub snippet's exact cache entry"

// OwnerPublishesGitHubSnippetRead publishes one live claimant's result under repository and
// connection generations, preserving credential expiry, cache serialization and eviction bounds.
const OwnerPublishesGitHubSnippetRead OwnerRule = "publish a live GitHub snippet read's bounded backing state"

// OwnerReadsGitHubSnippetGenerations compares only locally cached repositories' durable
// invalidation generations. It grants no repository admission or cached content access.
const OwnerReadsGitHubSnippetGenerations OwnerRule = "compare cached GitHub snippets' invalidation generations"
