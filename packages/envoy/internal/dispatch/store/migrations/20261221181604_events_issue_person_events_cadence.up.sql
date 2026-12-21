-- pgmigrate:non-transactional
-- The cadence cutoff skips a person's check-in without walking their check-ins.
create index concurrently if not exists events_issue_person_events_cadence
    on events (issue_key, id)
    where actor->>'kind' = 'user' and issue_key is not null and type <> 'plan.updated';
