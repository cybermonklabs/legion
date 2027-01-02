# Part C: notes for the LockAdvisory-family move and the first-ask commit

From C1PartC at 08:30Z, head 532bcd3afa9fe788f60f7a3c35fa12871e0a06c9 (legion/INFRA-7303-c1-turn-scratch). Order decided: the family move first, then the first-ask commit.

Production callers of the LockAdvisory family on main:
- api: access/project_proven_sessions.go:17-18, core/documentkit/agent_artifacts.go:17, core/sightkit/project_proven_sessions.go:14-15 (shared take), core/state.go:23-27 (person-marks, Space key, local take variable), going/going_plan_caller.go:53, issuekit/issue_patch_links.go:74, issuekit/opening_pull_request.go:57;
- delivery: repository_branches.go:211 and :279/288, stored_heads.go:415, :453, :463, window_link_reads.go:134, deploys.go:88/92 (already on the registry path);
- other: docs/new_document.go:91, mergebot/mergebotstore/staging_half_facts.go:39, store/lock_sql.go (LockPullRequestHeads, PullRequestHeadLockOf), store/machine_login_revocations.go:14 (also in part E's pull request).

Tests that call the family: delivery/lock_waits_test.go, window_github_readiness_fence_test.go, window_link_wait_answers_test.go, head_turns_test.go, cireconcile/head_turn_test.go, two mergebotstore tests.

None of deploys.go, window_link_reads.go, stored_heads.go, repository_branches.go, machine_login_revocations.go, turn_locks.go or lock_sql.go is in #22909's or #23014's file list.

The turn's statements for advisory locks (turnStatement, lineStatement with AdvisoryLine, turnTryStatement) are built from AdvisoryLock.Key: the rows' tries mean taking these locks through TryKeys/WaitKeys as owners are, so tryAndRead and standForOwners work for any row. Building AdvisoryLocks from TakeKey.SQL breaks for keys of two numbers.

Rows that need a try added (each with a StatementCapture and a key in testdata/keys_at_base.*): external-link, issue-create-external, person-marks (both modes), machine-login-approvals, agent-artifacts, project-artifacts, going-plan-writes, proven-sessions shared.

First-ask commit, registry half: firstask-wip.diff here (not built or tested). Still to write: GaveUp(asked, takes...) observing one wait per row and no hold; turnWriter.asked holding first-ask time and take per lock, recorded in turnTx.take before the queue's claim and in tryAndRead and standForOwners (passing AskedAt, deleting granted keys); GaveUp for every lock still asked when begin ends without a grant and, at the restart moment, for the locks a restarted background step leaves out; README :208, :221-223, :254; the tests and the last-try control. The busy-issue case with an outside holder fails under the control only if the writer retries rather than standing in Postgres's line: TurnLimits.Places 0 stops it standing; whether admit still accepts the write then is unchecked.
