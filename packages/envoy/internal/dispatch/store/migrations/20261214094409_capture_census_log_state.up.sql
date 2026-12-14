-- 20261214094409_capture_census_log_state.up.sql
--
-- The one progress row of the version census's completion and daily log runner
-- (cmd/dispatch/version_census_logs.go, read and written through store's census_log_state.go), so
-- every envoy-dispatch process resumes the same walk of the census. The runner takes no lease: a
-- pass claims this row for update skip locked, reads one page of documents with no connection of
-- its own held, then records the page against its claim.
--
--   cycle, cycle_day    the walk the row holds and the UTC day it walks for; cycle 0, with no day,
--                       is the walk no pass has started yet. A new walk replaces the old one in
--                       place: the row keeps no history.
--   after_artifact_id   the last document the walk passed, null at its start.
--   totals              the walk's counts so far in the census's own versioned fixed-size encoding
--                       (census.Totals), opaque to the store and null at the walk's start.
--   completed_at        when a pass recorded the walk's last page, null while it walks.
--   version             one more at each recorded page, which a record names with its claim.
--   claim_token,        the claim of the pass that reads the next page and the moment, on that
--   claim_expires_at    pass's clock, after which another pass may take the row over.
--
-- The release before this one neither reads nor writes the table, so it rolls beside this one
-- (cmd/dispatch/README.md, "Database migrations"). A new table; nothing existing is locked.
create table capture_census_log_state (
    singleton boolean primary key default true,
    cycle bigint not null default 0,
    cycle_day date,
    after_artifact_id uuid,
    totals bytea,
    completed_at timestamptz,
    version bigint not null default 0,
    claim_token uuid,
    claim_expires_at timestamptz,
    constraint capture_census_log_state_singleton check (singleton),
    constraint capture_census_log_state_cycle
        check (cycle >= 0 and version >= 0 and (cycle = 0) = (cycle_day is null)),
    constraint capture_census_log_state_totals check (octet_length(totals) <= 4096),
    constraint capture_census_log_state_claim check (num_nulls(claim_token, claim_expires_at) in (0, 2))
);

insert into capture_census_log_state default values;
