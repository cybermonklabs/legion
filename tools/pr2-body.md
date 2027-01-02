**This pull request merges only when the rollout of #17019 has ended and no pod of an older build remains.**

**Outcome:** an edit that waits for an earlier one is now held to the 1 MiB limit of a document too, so no browser's edit can take a document past it.

**Why:** #17019 holds each edit that lands at once to the limit. It lands an edit that waited without that check, because a process of the build before it would drop the sizes that the check needs (INFRA-7364).

**Change:**
- A new edit's sizes are recorded with it when it has to wait. When it lands, each original message is judged alone. The message that takes the text past the limit is refused whole, and the others are saved.
- The page that sent a refused message is told `DOC_TOO_LARGE` once the database holds the refusal, also when it connects again later, and keeps the edit in the browser.
- An edit that already waited when this build started has no recorded sizes and lands without the check, as in #17019.

**Proven by:** @PROOF@

**Not proven:** production's rate of refusals; and Firefox and Safari, since the browser cases use Chromium.

Checks: `dispatch results --issue INFRA-7364`, at @HEAD@.

Chain: stacked on #17019. It is retargeted to `main` when #17019 has merged.

## Production behavior delta

- **The switch:** one constant, `recordNewMessageFacts` in `docs/page_update_size.go`, from false to true. There is no setting for it.
- **Database:** no migration. New rows of `doc_guarded_ranges` fill the columns that #17019 added.
- **Merge order:** a process of a build older than #17019 can split the row of a waiting edit and drop its sizes, and the document can then fail to load. So no such process may run beside this build. Live rows in `server_processes` do not show that none runs, because a process that missed its heartbeats can still serve.
- **Rollback floor:** it rises to the first release that holds #17019, for the same reason. `ROLLBACK_FLOOR_COMMIT` and `rollbackFloorRelease` name #17019's merge commit, and `processes.md`, `running-dispatch.md` and `build-dispatch-build.sh` name the release. The two-build tests of the floor then run this build beside #17019.
- **An edit that waits for something its process has not read yet:** where such an edit replaces text that the process has just read from the database, the process loads the document again. The page keeps the edit, sends it again and it is saved (`TestAnEditOfWhatItsRoomHasNotReadIsTakenWhenItIsSentAgain`).

## Contract change census

| Contract | Producers | Readers | What each reader needs |
| --- | --- | --- | --- |
| The size columns of `doc_guarded_ranges`, now filled for new edits | `docs/guarded_markers.go`, `docs/owed_parts.go` | `docs/guarded_blob.go`, `docs/room_catch_up.go`, `docs/persistence.go` | Nothing. #17019 reads and keeps them already. An older build does not, so it must be gone. |
| `ROLLBACK_FLOOR_COMMIT` and the release it stands for | `packages/envoy/scripts/dispatch-build-pins.txt`, `build-dispatch-build.sh` | `twobuild_step_test.go` (`rollbackFloorRelease`), `newest-public-release.test.sh`, `processes.md`, `running-dispatch.md`, `packages/dispatch/e2e/README.md` | Changed here. |

**Searches at @HEAD@:** `git grep -n recordNewMessageFacts`, and `git grep` over the whole repository for `doc_guarded_ranges` and for `ROLLBACK_FLOOR_COMMIT|rollbackFloorRelease|release_floor`.

**Rollout order:** #17019's build on every pod first, then this one.
