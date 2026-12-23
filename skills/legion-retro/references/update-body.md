# Update pull request path lines

1. **Save a nonempty body.** Save the body in a directory that you make with `mktemp -d`.
   Stop if the read is empty.

2. **Edit only the path lines.** List the paths changed at the last step's head.
   Write the body back through GitHub's API; use `gh api --help` for the write.
   A body edit changes no commit, so it moves no result or approval.
