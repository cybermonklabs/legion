Status: source audits completed at ed48b3d2; no formal review submitted. Repairs and final-head evidence remain pending.

The deep audit found the two correctness issues recorded in app-id-finding.md and timeout-finding.md. The structure audit initially approved structure only, then confirmed both correctness issues on reading and changed its overall verdict to CHANGES. The deep audit found no new private-data exposure; this was source review, not runtime verification. No reviewer build or test ran.

Smaller notes, with no additional approval condition: publicationJournal has four flags plus window() for two configurations; readVerdicts has broad filter modes and omits stored App ID from its scan; reservation release SQL is repeated; ReserveCheckWrite implicitly records merge-bot. The store guide asks for changed CHECK values in HoldCheckRows coverage and function creation before table-locking trigger installation. The existing refuseVerdictReads narrative comment can be deleted with implementation repairs. This delivery keeps CheckPublisher's interface as the task requires.

The builder's PR text reports 54 to 125 ms migration times from an earlier head and 76 selected cluster targets passing at c6726dfa. Neither was measured at ed48b3d2. The reviewer did not run those tests. Tester-4 reported that final whole-server proof needs the new rollback floor. No result is carried by this evidence branch.

The bot and window use the same session lease, but pool writes can survive lease loss. The withdrawn wider exemption allowed old recovery and new late receipt to lock opposite table copies. The builder reported 9 deadlocks in 2340 transactions; the reviewer did not observe that run or prove it used the exact static trace.

The current design is the column-based exemption in dispatch://INFRA-10507/comment/20f155af-146d-44f1-a00e-1cf51945f5c4. Status: both scratch findings are fixed on source reading at 4c1ec4f8; one App-ID case remains; tests not observed. See 4c1ec4f8-assessment.json. This record approves neither the final implementation nor its tests.
