-- 20261215183812_delivery_reads_owed_lane.up.sql — the owed reads take the reason 'lane'.
--
-- With DISPATCH_CI_EVENTS_INTAKE on, the GitHub intake reads no deploy or PR-checks run of the deploy
-- repository, since the CI lane carries the same deliveries; it owes the run's read for each such
-- envelope instead, under the reason 'lane', due a grace later (delivery.Intake.oweLaneRun). The CI
-- intake owes 'lane' reads too: of a run at the attempt of a job that came before that attempt's
-- run delivery (delivery.ciIntake.holdJob), and of the end of a run it stored running whose
-- deliveries the listener does not relay, a pull request's run among them (delivery.oweRunEnd). No
-- read was made for such a row. The repair settles it with no read where the stored run already
-- holds what was owed (delivery.storedRunMeets), and reads GitHub where the lane lost it.
--
-- The widening follows 20261211035406_agent_token_scopes_issue_create.up.sql: the reason check is
-- replaced in one statement, dropped without cascade and added back not valid, so no stored row is
-- read, and ACCESS EXCLUSIVE on delivery_reads_owed lasts for the catalog write alone under the
-- runner's lock_timeout. Every stored row satisfies the wider check. The release before this one
-- writes none of the new reason and reads one as a reason it does not know: its repair reads the
-- run from GitHub and settles the row as it does any other, so the two builds run against this
-- schema at once, and rolling back past it is an image rollback alone.
alter table delivery_reads_owed
    -- squawk-ignore ban-drop-constraint
    drop constraint delivery_reads_owed_reason_check,
    add constraint delivery_reads_owed_reason_check
        check (reason in ('failure', 'refusal', 'unmerged', 'unlabeled', 'behind', 'lane')) not valid;
