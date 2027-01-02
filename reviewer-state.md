# INFRA-10507, reviewer: state at 2027-01-02 06:15Z

Side pull requests: `submit_review` with `pull_request` and the full `head`, and no `handoff_complete`. Only #20148 gets `handoff_complete`.
Where `submit_review` answers REVIEW_HEAD_MOVED with an older head, the daemon's record is behind: ask the architect for `assign_review` at GitHub's head.
The pod is replaced on 2 January; a pause can begin at 09:30Z. Push by 08:45Z.

## #22176, the lock rule (implementer-7)
- APPROVED at 871c31b473a55c46b8057275961dab91da348bd0, review 6588491553. The merge needs its green `ci`. INFRA-10506, INFRA-10513 and INFRA-9582 wait for it.

## #22521, the test that events_write_id turned red (implementer-8, written by the architect)
- APPROVED at c429b9dfe33feb7a7fd49793fd9e02e9863a526a, review 6588473358. The merge needs its green `ci`.

## #22573, the follow-up of #22176 (implementer-7)
- Changes requested at e52c84b20ac3eebefd44387c7fbefbbf0f35228f, review 6588499740. Both audits ran (LockListDeep, LockListShape).
- Blocking: `dropsWhatPointsTo` must use the tables whose OID is gone, not those whose name is gone; the name lookup of `droppedRelations` needs the current schema.
- Smaller: README.md:302 on a replaced table; `fs.Glob` hides a directory that cannot be read; the refusal of a migration in both places is not needed.
- Next: after #22176 lands, it gets a merge of main and these fixes. Read only the new lines, then decide.

## #22156, the unique index events_write_id
- Merged as 83305f0b489ea24d596f65600379a6d60cab9d6b.
- For the later task unused-writes: two texts still name only event_write_ids (api/apicode/issues_codes.go:132, and the description of the status-writes route with its schema).

## #20148, small-rows (implementer, tester)
- Read whole up to cae0c656911d483aacd556a38861aecfa2372387 (main 01034ae73e3ad5cb141fc5a1bb89f2deca147c74). No finding. Not approved.
- Since 4407fe542fb3: our closing migration 20270101124600 is gone, because #22407 on main closes search_term_queue (20270102040756). The new test of #22407 in upkeep/request_writer_test.go adds its own row.
- `l-cae.txt` holds our lines at that head, one per line; compare the next head with it (`lines.sh`, or `api_lines.py` on the JSON of GitHub's compare when the pod is short of memory).
- Red at 4407fe542fb3 and not ours: dispatch_issue_rls_previous_test (repaired by #22390), round_trips_test and round_trips_threads_test (#22344), TestARouteOnTheRequestPoolAsksAsItsCaller (#22560, open).
- I told the tester that I accept no carry of c-values-kept from 4407fe542fb3 to this head: run it beside v102.0.0 (the floor since #21907) and v102.3.0.
- Approve only after the tester's handoff, the builder's go_vet_linux and versions_test, and a green `ci`. Then `submit_review` and `handoff_complete`.
- No defect, or smaller, to name in the review: the new seed fills no search_term_stats; leftover names wait for the wave that drops the tables (kept-edits.ts, issue_close_passes_test.go:654, object_node_address.go:26, sidebyside/comparison/fields.go:140, clock_test.go); the later drop of embedding_window_states is planned for second-wave.
- Agreed departure: no column mergeable_read_since.

## #22239
Closed: #22171 had landed the same file on main.
