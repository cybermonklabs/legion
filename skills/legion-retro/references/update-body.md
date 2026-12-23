# Update pull request path lines

1. **Save a nonempty body.** Save the body in a directory that you make with `mktemp -d`.
   If the read fails or returns an empty body, stop and tell the architect as `skill://legion-retro` directs in "When the retro stops".

2. **Edit only the path lines.** List the pull request's changed paths at `<head>` from retro step 1.
   Read `gh api --help`. Write the body back through GitHub's API.
   The edit changes no commit. Results and approvals stay at the commits they already apply to.
