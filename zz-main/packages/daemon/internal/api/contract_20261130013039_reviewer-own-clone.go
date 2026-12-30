package api

// 20261130013039 reviewer-own-clone: The reviewer reads the change from a clone of its own. A pod's reviewer is told `LEGION_WORKSPACE` at `/legion/reviews/<owner>/<repo>/<issue>` (workspace.ReviewLocation), not the issue's workspace, and `LEGION_DEFAULT_BRANCH`, `LEGION_REVIEW_HEAD` (where the daemon records the pull request's head), `GIT_CONFIG_GLOBAL=/dev/null`, `GIT_CONFIG_NOSYSTEM=1` and two more `GIT_CONFIG` pairs (`core.fsmonitor=false`, `core.hooksPath=/dev/null`). The reviewer's role-init makes that clone, a partial clone of the issue's shared clone over its `file://` URL, or brings it to the head before the shim starts there, and refuses to start the reviewer where its `HEAD` is not that head; every other role's role-init covers `/legion/reviews`; the launcher maps the review location back to the issue's workspace for its lock sweep and its recreated notice; and the image's git wrapper changes every git command of `LEGION_ROLE=reviewer`. A pod an image before this entry made runs a role-init that makes no such clone, so the floor is this entry (DaemonAPIFloor): a reviewer starts only in a pod at or above it, and every pod below it takes one paced update round.
const reviewerOwnCloneContract = 20261130013039

func init() {
	registerEntry(contractEntry{id: reviewerOwnCloneContract, slug: "reviewer-own-clone"})
}
