# Enabled branch scope

Read this for branch/repository scope after that support is enabled.
Until then, use the approved explicit per-part/head mapping in `skill://legion-pr-state/references/check-results.md`.
Do not wait for a writable `branches` attribute or claim an aggregate pass while parts remain open.

A `branches` entry names a branch in every repository, or `<owner>/<repo>:<branch>` in that repository alone.
A scoped check requires every matching open head.
With none open, use the final head of the last matching pull request to merge.

An unscoped check is whole-issue work. A named part still open makes it `not_yet_due`.
With no named part open, it uses every applicable open head.
With none open, use the final head of the last merge.
An unscoped `ci_repo` check defers only for parts in that repository.
It uses only that repository's heads, never another repository's basis or subject.

Do not run a `not_yet_due` check as a substitute for the current part's evidence.
An unordered merge set or a failed read leaves the required head unknown.
An ordinary pass and fail at one required head remain unknown until false evidence is retracted.
`--at` bypasses scope and deferral. Use it only for diagnosis.
Preserve each carried pass's evidence and exact original negative control under the shared result procedure.
