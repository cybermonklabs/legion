-- Admit the reason for the outbox's notice to an issue's architect (outbox.addIssueArchitect). The
-- notice goes to a session, so the role check still limits role recipients to the three existing
-- reasons.
-- Locks: ACCESS EXCLUSIVE on event_recipients until commit, under the runner's lock_timeout.
-- The check is NOT VALID, so the change scans no rows and applies to every new write. Roll back
-- the image with the widened check in place so it still admits rows already written.
alter table public.event_recipients
    -- squawk-ignore ban-drop-constraint
    drop constraint event_recipients_reason_check,
    add constraint event_recipients_reason_check
        check (reason in ('route', 'claimant', 'credit', 'author', 'follower', 'answer-party',
            'previous-claimant', 'controller', 'published', 'check-in-change', 'architect')) not valid;
