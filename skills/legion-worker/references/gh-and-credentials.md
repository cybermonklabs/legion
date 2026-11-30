# gh's variables, and the credentials your pod carries

Read it before you set a gh variable, and before you report a resource unreachable or read a GitHub `404` as no access.

- Never run `gh config set` or `gh alias set`, and leave `GH_TOKEN`, `GITHUB_TOKEN` and `GH_HOST` unset:
  a set variable outranks the gh directory the daemon refreshes.

- Before you report a resource unreachable, or read a GitHub `404` as no access, try the call through `skill://agent-secrets` and read the profiles in `AWS_CONFIG_FILE`.
  Request a secret only for your issue's work.

## Commits and pushes

1. **Let the shell add trailers.** The pane's jj adds `Omp-Session:`, `Legion-Role:` and the deployment's `Dispatch: <KEY>` line. The git wrapper adds the first two to `git commit`. Git-created merges, reverts, cherry-picks and rebases receive none.
2. **Repair missing trailers before pushing.** Describe the unpushed commit again in the pane's shell. Add `Dispatch: $LEGION_ISSUE_TRAILER` yourself only when that variable is set and the description adds no issue line.
3. **Clone unrelated repositories outside `$LEGION_WORKSPACE`.** A clone inside it receives this issue's stamp.
4. **Restart a returned planner at the remote tip.** When the issue returns from implementing, use `jj -R "$LEGION_WORKSPACE" new legion/<KEY>@origin`.
5. **Add the Legion footer to pull request comments.** Use `<!-- legion: {"session":"<session-id>","phase":"<phase>"} -->`. Add none to Dispatch comments or messages.
6. **Use the broker only for a permitted write.** A pull request comment your App cannot post takes the repository-scoped implement App token under `skill://legion-architect/references/operations.md#the-token-the-secrets-broker-lends`. A branch your App cannot create goes to the architect as the implementer's work. Other denied writes are findings. Do not ask another session to bypass a denial.
