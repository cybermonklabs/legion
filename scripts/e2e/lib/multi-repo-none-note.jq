# multi-repo-acceptance.sh's `negative no-repo` note check: whether the latest repository note
# among the posts of $actor, the daemon's session (legion-daemon:<PROJECT>), is the exact
# none-note $none followed by the daemon's outbox marker; false when the daemon posted no note.
# A repository note opens with "Legion did not admit this issue:" or, for a change of repository
# the daemon cannot apply yet, "Legion did not move this issue off " (noteRepositoryChangeWaits,
# in packages/daemon/internal/workflow/repository.go). Input: the issue's events
# (GET /api/v2/issues/<KEY>/events), where the daemon's note is a comment.created, or a
# message.created from a daemon before comments.
# A post its author deleted reads with deleted_at set and no body: it is no note, so it is passed
# over before its body is read, and the latest standing note decides.
[.items[] | select((.type=="comment.created" or .type=="message.created") and .actor.kind=="session" and .actor.id==$actor and .payload.deleted_at == null
  and ((.payload.body | startswith("Legion did not admit this issue:"))
    or (.payload.body | startswith("Legion did not move this issue off "))))]
| sort_by(.seq) | last
| if . == null then false else (.payload.body | startswith($none + "\n\n<!-- legion-outbox:")) end
