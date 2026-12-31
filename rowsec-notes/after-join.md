# The joined branch (`joined`: rest + pull request 10581), what is connected and what waits

Connected (uncommitted until noted): graph.go (nodeEdges, folds, loaders, blockHolds, edgeFrom, lastAskEdits), visibility.go (artifactStoreAddress), backlink_counts.go, reasoning_nodes.go, closure.go (source key), excerpts.go (citing key).

Not needed: hidden ends in closure.go. Closure resolves each distinct end once (resolveNodes) and drops a hidden one, so SQL tests change no answer. Bring only a test for each kind of end.
Not needed: comment parents (reply_to, ask_id, replies_to_block) share the comment's issue or document. Messages: parent read through the table's policy.

Waits for INFRA-10020's store part (dispatch_graph_node_recorded, link policies, viewerSeesEveryProject): sourceVisibility/unreserved*, nameHiddenPeople, visibleLinkEnd, deciderListed, sessionSourceVisibility, visibleSessionParent, `having nothingLimited`, refsSourceSeen, parentSeen/issueSeen in reasoning_nodes.go.
Skipped, plan only: currentRelations' block kind as a value, mention arms by readOnce, issueItemBlocksArm for each item kind (10581's plans are measured).
API: the server installs the viewer source on every request (RequestContext), so inReferenceSnapshot needs no line of its own; only the test of both "Referenced by" routes on the request role.
Footnotes (`CalledFootnotes`): the request reads the document through its policy, a hidden one is "not found" and is left unread. No error return is needed. Check DocumentVersionAt.
CalledFootnotes (version 0) reads through the docs service, outside the row policy. No line is needed there all the same: each caller takes its blocks from nodes read under the request's policy, so none names a document that the reader does not see. Tell INFRA-10020.
UnresolvedMentions waits for the store part: it needs VisibleEnd to be not true of a missing or hidden item, and in this base it is true of a missing one.

Added on 2026-12-30, after the first join:
- Not needed: approval requester names (`core/approval_references.go`: `ProjectApprovalReferenceNodes/Links`, `HiddenApprovalReferenceRequesters`). `HideSessionActors` (api/server.go) replaces a hidden agent in every JSON answer and tags it again.
- `bodyNotModified` is replaced by `core.SightedTag` on the five tagged routes (in the first pull request).
- The short-card read of interaction nodes is already inside `refs/interaction_nodes.go`.
- Rule 5 is written on `joined`: `GET /references` (v1, v2) and `/references/questions` are `SightFiltered`; the access walk has calls for them.
- Both "Referenced by" routes: their tests run with row security on (`storetest.TurnRowSecurityOn`) on the request pool.
- Names: `TestNoReferenceReadNamesAnAgentThatItsReaderMayNotSee`. The 410 of a deleted document still names a hidden agent in its sentence (`error`), since the answer layer replaces actor objects only. The repair is `deletedArtifactBody`, which INFRA-10019 brings with "Shared pieces 2". Do not write it here; test it once the base holds it.
- `NoteRefusalItem` in `askHoldsState` and `findWrittenNode` (`api/node_state.go`) waits for the second half of `refusal_items.go`: on this base nothing puts `refusalItemsKey` in a context, so the lines would do nothing and have no test.
- The sentence "An address in its text that leads to no item ..." of the two `artifacts/{id}/references` descriptions, and the two lines of `reference-graph.md`, wait for `UnresolvedMentions` and `nameHiddenPeople` (INFRA-10020's store part), since they would be false now.
- `decision_entries.go`: the key line is on `rest`.

## The conversation tree (second pull request, after the base holds #17231)

Thread: dispatch://INFRA-7284/comment/7196e416-7a44-4eda-80dd-bfc4a5c784aa. My design is the reply to it ($D/doc/c-conv.md).

- issuetree/conversation.go: conversationWalk as owner gives only the structure; a second statement under the policies answers shown/removed; the mark joins graph_nodes with conversationNodeSeen; place() keeps no quote of a hidden document: in the final select `coalesce(document.seen, c.anchor->>'artifact_id' is null), coalesce(document.gone, true)` (comment 4517c11c; ours, not #14201's). TestTheConversationNamesOnlyADocumentTheReaderSees must be red without it. New owner rule on GET /issues/{key}/tree (v1, v2; find the routes with the reader).
- api/core/responds_to.go: readRespondsTo reads ConversationParentSQL as owner; resolveUnder stays with the reader. Rule on every route that takes responds_to (comments, asks).
- Look also at graphstore.Siblings / PlaceRank in placeKey: under the policies a hidden sibling is missing, so a new row's rank can equal a hidden one's. Decide with a test.
- conversation_test.go's plan test changes the text of conversationWalk by strings.ReplaceAll: keep its marks.
- The walk's two statements read in one snapshot (one repeatable-read transaction): check whether the route has one today (INFRA-10019's architect, 19:38Z).
- One sentence at ConversationPage's doc comment: a reader can miss or repeat a node when a hidden parent moves between two pages.
- responds_to: under the policies the answer for a hidden parent is word for word the one for a deleted parent (INFRA-7181's architect, comment b0f7185e). The refusal is on their list of accepted signs.
- The next shared base takes #17231 in with main; its commit is named on INFRA-10020's thread.

## Joining with pull request 10581 (tried 2026-12-30 20:10Z)
`git merge-tree joined c8ec7c3ca772` gives 1,759 conflicts, nearly all in files that no commit of ours touches: the merge base is 084df742f389, and the shared base holds later content of main under other commits. Do not join directly. Wait until `row-security/shared-pieces` holds main with 10581, merge that base into `row-security/references`, `rest` and `joined`, and solve only our own files there.

## Decisions of 2026-12-31 (dispatch://INFRA-7284/comment/1aa2f4f8-afbb-4815-8ed0-102b659ad7af)
- The missing changed_by_run of PUT /api/v2/comments/{id}/body stays in #17375 (3f4d9e87, scratch/INFRA-7284-rowsec-4). Name the fault and its test in the body of #17375.
- Rule 6 of 9a goes into the SQL of keptAskCountSQL (refs/kept_counts.go), not into keptAskCountStatementWith: the Inbox takes its statement from refs.AskBacklinkCountRead (#17859). Draft #14413 has the reader rule as SQL over the same parameters. Test on the Inbox itself, with the control that takes the rule out of the SQL. Write it once #17859 is in the base.
- No merge of main and no carry by hand before INFRA-10019 names the new base (dispatch://INFRA-10020/comment/2f61b1ea-0e22-47b8-88bc-6d716226dc2c). No new file in the root of api.
- Rule 6, what stands (read 2026-12-31): #17375 has it already as keptCountReader, one of the `checks` in keptAskCountStatementWith, with TestARequestReadsTheKeptCountOnlyWhereItSeesEveryProject. #17859 (head 20fd23a3) splits that function: the `checks` move to keptAskCountSQL, which AskBacklinkCountRead (the Inbox) also calls. In the merge keptCountReader goes into the `checks` of keptAskCountSQL. Still to write: the test on the Inbox (inbox/integration/read_test.go, beside TestReadTakesAnExactStoredCountWithoutReadingTheAsksLinks), and its control.
- #14413 (head b27de683) does the same through a SQL function, public.dispatch_kept_ask_counts_v1(ids, definition, credential), and keeps an ask with a restricted source out (keptSourceRestrictedSQL). It changes the same lines: whichever is second takes the first one's form.
- The changelog fragment of the changed_by_run repair is 7073f96f (packages/envoy/.changes/unreleased/comment-body-run-mark-Fixed-20261231-010000.yaml). PATCH v1 and v2 pass no If-Match, so they always kept the mark.

## For the body of #17375 at its next push
- Fault that main has too: PUT /api/v2/comments/{id}/body answered before the line that states changed_by_run, so a comment edited there for a run kept no mark of the run. Test: TestEachCorrectionOverV2MadeForARunNamesWhatItChanged/PUT_/api/v2/comments/{id}/body. Red without the repair in run tNarrow (a1b53d38), green with it in 20261231T003624Z-23cd2d49f23b-b8e1 (23cd2d49).
- A behaviour to name: a run whose model was given an item of a project (going_request_sources) carries that project in target_project_keys. A reader who loses the project no longer finds the run's node at all; before, the node stood with its frames withdrawn. An item that the answer only cites (going_events) does not do this: that node stands, withdrawn. Seen in runs/local1.log (request row: target_project_keys HIDE,SEEN; viewer sees SEEN; found=false). Test: TestAShortAnswerCountsOnlyTheOpenChildrenItsReaderMayRead.
- TestReversalRechecksSignInAfterTheRunHeaderRead fails alike on the base f82c247b (going_command_review_controls_test.go:1125, a write on the request pool with no viewer): not of this subject.
- State 2026-12-31: the branch's line is 337b88c31fbe6cef7299850842e947fc1182e57f (scratch/INFRA-7284-rowsec-4). Every test that failed on ours alone passes: run 20261231T003624Z-23cd2d49f23b-b8e1 (74 of 75 asked, the waits were load) and runs/local3.log for the last two. Control of the short answer's test: runs/local4control.log.

## Controls, second pass (31 December)

All 21 controls of `controls.py` are red and the baseline passes (`runs/controls2.txt`). The commit is e467f3a4 on `scratch/INFRA-7284-rowsec-4`, "the tests of hidden links make their own row policy". Still to do: controls for the new API tests.
