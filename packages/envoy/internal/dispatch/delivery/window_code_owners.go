package delivery

// A push records this invalidation for rollback images that read the CODEOWNERS file.
var windowCodeOwnersPaths = [...]string{".github/CODEOWNERS", "CODEOWNERS", "docs/CODEOWNERS"}
