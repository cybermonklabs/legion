-- 20261215051201_delivery_reads_owed.up.sql
--
-- The reads of GitHub the delivery timeline is owed: each merged pull request and each run of the
-- deploy repository's two workflows whose read the GitHub intake could not finish for the delivery
-- it handled. The listener has answered GitHub for that delivery, so GitHub does not send it again.
-- The intake writes the row before it acknowledges the envelope, and hands the envelope back to
-- NATS where it cannot (delivery.Intake.readOwing). The delivery reconcile's repair reads what each
-- due row names (delivery.Reconcile.repairOwedReads), and the intake's next finished read of the
-- same pull request or run deletes the row too.
--
--   repo, subject, number  the pull request (subject 'merge', number its number) or the run
--                          (subject 'run', number its run id), with the repository named as the
--                          envelope names it, the name delivery_pull_requests and delivery_runs key
--                          their rows by.
--   run_kind               for a run, the workflow the settings named it a run of when it was owed:
--                          'deploy' or 'pr_checks', as delivery_runs.kind; null for a merge.
--   run_attempt            for a run, the attempt the owing envelopes named, the latest where they
--                          named several; null where none named one.
--   completed              for a run, whether an owing envelope reported that attempt completed: a
--                          read that finds GitHub still reporting it running, or an earlier attempt,
--                          leaves it owed, since the completion is what that envelope brought. An
--                          owe of a later attempt takes its own completion, since the run's row
--                          holds its latest attempt alone (delivery.runObligation). False for a
--                          merge.
--   reason                 what the last read found: 'failure' where GitHub did not answer (a 5xx, a
--                          timeout, a rate limit) or a write failed; 'refusal' where GitHub answered
--                          that it cannot give the pull request or the run (a 404 or 410, a 403, a
--                          repository the App cannot read), which a moment after the event can be
--                          GitHub not yet caught up; 'unmerged' where GitHub does not yet report
--                          merged a pull request its event reported merged; 'unlabeled' where a pull
--                          request of the deploy repository carries neither task label yet;
--                          'behind' where what is stored is behind what the read must find: for a
--                          run, GitHub's answer or the row it leaves is an earlier attempt than an
--                          envelope named, or still running after it reported that attempt
--                          completed; for a merge, the pull request's row as stored disagrees with
--                          GitHub's answer after a read that began later wrote it.
--   delivery_id            the GitHub delivery (the envelope's source_event_id) that last owed the
--                          read, empty where its envelope named none.
--   reads                  how many reads of the repair left the row owed.
--   owed_at                when the read was first owed; owing it again leaves it.
--   last_owed_at           when the read was last owed.
--   next_read_at           when the repair reads the row next: the moment of its last owe, then
--                          later after each repair read that leaves it owed
--                          (delivery.owedReadBackoff).
--   revision               new at each owe. A reader takes it, with run_attempt and completed,
--                          before it reads GitHub, and deletes or moves the row only while the row
--                          still holds all three, so an owe made during a read stands whatever that
--                          read found.
--
-- The repair drops a row first owed longer ago than the timeline's 28 days
-- (delivery.BackfillWindow), naming it at ERROR.
--
-- A new table that no other table's key names: nothing existing is read, locked or rewritten, and
-- the release before this one neither reads nor writes it, so it rolls beside this one
-- (cmd/dispatch/README.md, "Database migrations"). Rolling back past it is an image rollback
-- alone: the release before acknowledges a failed read with nothing owed, and its scans read what
-- they find.
create table delivery_reads_owed (
    repo text not null,
    subject text not null check (subject in ('merge', 'run')),
    number bigint not null check (number > 0),
    run_kind text check (run_kind in ('deploy', 'pr_checks')),
    run_attempt bigint,
    completed boolean not null default false,
    reason text not null check (reason in ('failure', 'refusal', 'unmerged', 'unlabeled', 'behind')),
    delivery_id text not null,
    reads bigint not null default 0,
    owed_at timestamptz not null,
    last_owed_at timestamptz not null,
    next_read_at timestamptz not null,
    revision bigint generated by default as identity,
    primary key (repo, subject, number),
    constraint delivery_reads_owed_run_kind_of_run check ((subject = 'run') = (run_kind is not null))
);

create index delivery_reads_owed_due on delivery_reads_owed (next_read_at);
