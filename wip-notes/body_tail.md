
### Why the stored links and values go in a migration and not in a background job

`graph_tuples` has over 100 million rows, and no index begins with the kind of a link. The file finds all rows before it deletes the first: the links from the nodes of the people, the values from the nodes of the decisions, through `graph_tuples_as_of_in` and `graph_tuples_values`. It then deletes by `seq`. On production the search took 2.3 s over 11,619 decisions, with index scans alone and no lock on a row, and found 0 links and 0 values (2 January, 03:45Z, before release 1 deployed; release 1's triggers write a few). In a test database with 80,000 such rows over 40,000 decisions, this file took less than 1.5 s. Beside them, 1,945 writes of other rows of the same decisions went through, and the longest took 41 ms (93 ms before the migration).

## Contract change census

| Contract | Who writes or reads it | What changes for them |
|---|---|---|
| view `answer_agreements`, table `decision_keeps` | no program since `legion-envoy-v102.7.0`; the triggers of `agreements` | gone. `git grep "decision_keeps\|answer_agreements"` over this tree finds no statement of the product that reads or writes either. What is left: run migrations, the three Go files that render them (`row_security_agreements.go`, `row_security_migrations.go`, `row_security_one_plan.go`), `key_fill.go`, which ends their two steps, tests, records in `testdata` and under `tools`, and the guide on backfills. No deployment job and no login of production names either ([the searches](dispatch://INFRA-10514/comment/ead0cff7-8eaf-43ff-b1be-018f823d2b8a)) |
| links `kept_by`, values `kept_text_sum` in `graph_tuples` | the same triggers; no reader | gone |
| attributes `kept_by`, `kept_text_sum` of the block type `decision` (`GET /api/v2/block-schema`, `blocks.json`) | the document service, the web app, the editor | they stay declared and hold nothing: the server drops them from each write, and no link or value comes from them. A removal would close each open document for the older server beside this one (code 4409) |
| API fields `kept`, `kept_by`, `kept_text_sum`, event `decision.kept` | `dispatch` command, web app, Legion | no change |
| rows `decision_keeps`, `answer_agreements` of `key_fills` | the key fill | they stay, ended. An older server would add a missing row again. This version ends both again where a restore has opened them |

## Order of the rollout

1. #22160 and #22250 are on `main`. R is `legion-envoy-v107.3.0`, the first release that holds both.
2. The pull request that moves production to R merges in agent-infra. From then on this pull request may land.
3. R runs alone in production. The old places and `agreements` are compared there once more. At a difference, the release with this change is stopped.
4. Production takes the release with this change. Its migration makes the same comparison before it deletes anything, and stops at a difference.

What counts is the hour in which the migration runs in production, not the hour of the landing ([the decision](dispatch://INFRA-10505/comment/26704b76-72be-40cc-8360-cb793b0b5c7b)). No older server runs in that hour, because the rollback floor lets production take this release only after R.

A revert takes back the program alone, and keeps the floor. Where none of the three files has run in production, it empties all three. Where some have run, those keep their text and the others are emptied. Where all three have run, there is no revert ([the rule](dispatch://INFRA-10505/comment/e509cd1b-f603-43ae-9f49-d429fb6a3c74)).

A server of 103.0.1, which does not hold #22250, serves people on a database without the old places, and its key fill finds nothing to do there, because both rows stay ended. A return to it leaves nothing to repair. The rollback floor forbids one all the same.
