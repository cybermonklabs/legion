This pack is untested. The parent runs it in a build Job with an isolated PostgreSQL server after integrating final P0 and the hook described in integration/LoadBeforeLock.md.

files.txt names the ten paths changed in the bounded workspace. files/ contains copies at repository paths. Apply the diff for shared files; copying livewrite.go, stored_head.go or api/BUILD.bazel over an integrated tree could remove P0 or another worker's changes. production.patch contains just the helper and the join gate. It does not contain the P0 hook.

From the integrated repository root, invoke:

```sh
bash /path/to/servers-job/run.sh
```

The runner uses the Job's LEGION_TEST_PG_DSN, or the remote runner's existing DISPATCH_TEST_DATABASE_URL. It never reads OMP_SESSION_SQL_DSN_FILE. It first compiles the API tests, then vets docs and api, runs five API tests (eight leaf cases), runs six older docs tests, runs the four controls and restores source after each one, then reruns the five API tests. It records complete JSON test logs in the scratch directory it prints.

The log verifier requires the expected top-level and leaf counts, no skips, a terminal event for every started case, and no build failure. A control is accepted only if its named test fails. A compile error is not an accepted control result. expected.tsv lists each expected outcome.

Controls:

- 1-question-under-the-lock.patch returns an unmarked context without asking. joinLiveWrite asks at the old point. TestAnEditAsksTheOtherServersBeforeItsLock must report the first flush under the lock.
- 2-mark-for-every-document.patch reads only the mark's presence. TestAnEditsRoomQuestionMarkAppliesOnlyToItsDocument must report that the second write answered before its own question.
- 3-mark-without-asking.patch marks the document without flushing. TestAnEditStoresTheTextTheOtherServerHeld must fail in its held-before-question case.
- 4-no-late-write-share.patch removes the share question from refuseLostWrite. The taken-after-the-answer-and-before-the-lock subtest must fail because its required refusal is absent.

The controls that leak a turn on a question error or admit every edit to the conditional queue require final P0 source. Their insertion points are described in the report; this pack does not guess P0's control flow. The cancellation and full-queue tests are included in the head run.

The Bazel target check, source formatting and gazelle remain separate parent checks. No command in this pack has run in the session pod.
