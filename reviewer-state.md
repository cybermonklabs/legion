# INFRA-10507, reviewer: state at 2027-01-02 05:15Z

Side pull requests: `submit_review` with `pull_request` and the full `head`, and no `handoff_complete`. Only #20148 gets `handoff_complete`.
The pod is replaced at about 11:05Z on 2 January. Push by 10:00Z.

## #22176, the lock rule (implementer-7)
- Changes requested at ecf43788670bc90595c3e2e566cbd0cb10b05c1a, review 6587897342: the lock test was too slow, the trace forgot a lock given back through a savepoint, a renamed table counted as dropped.
- New head dfa8592210b5a6c6290ce8181eedbfe28846d991, two commits. All three points are fixed, each thread is answered, and I have read the new lines: no finding. The three lock tests pass in 15.0 s, 2.5 s and 0.1 s (run 20270102T045029Z-dfa8592210b5-941e).
- Two audits read the new lines (LockRuleRoundTwo, LockRuleShapeTwo). Left: their results, `ci` at this head, the approval. INFRA-10506, INFRA-10513 and INFRA-9582 wait for it.

## #22156, the unique index events_write_id (implementer-9)
- Merged at 04:55:41Z as 83305f0b489ea24d596f65600379a6d60cab9d6b.
- For the later task unused-writes: two texts still name only event_write_ids (api/apicode/issues_codes.go:132, and the description of the status-writes route with its schema).

## #20148, small-rows (implementer, tester)
- Read whole up to 0bc8fdd54051ae2d56bd66b5472631ec8cc5936a. No finding in the code. Not approved.
- Head now 4407fe542fb3df306fbdbc49aa8bc9990385ec11, a merge of main 9645d6926a217e6ab48c39e25124f60fc0929781. Two files conflicted: the OpenAPI file of PATCH /api/v2/issues/{key}, and store/row_security_policies.go (closedAfterContentPolicies holds the names of both sides).
- The description is right at this head (read at 05:12Z).
- The tester has no open finding and carries nothing. At this head it runs c-values-kept beside v102.0.0 (the floor since #21907) and v102.3.0, and the 30 parts of store_test. The builder runs go_vet_linux and versions_test.
- Approve only after the tester's handoff, the builder's runs and a green `ci`. Then `submit_review` and `handoff_complete`.
- No defect, or smaller, to name in the review: the new seed fills no search_term_stats; leftover names wait for the wave that drops the tables (kept-edits.ts, issue_close_passes_test.go:654, object_node_address.go:26, sidebyside/comparison/fields.go:140, clock_test.go); the later drop of embedding_window_states is planned for second-wave.
- Agreed departure: no column mergeable_read_since.

## #22239
Closed: #22171 had landed the same file on main.
