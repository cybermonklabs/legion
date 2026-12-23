-- 20261204124952_issue_sessions_fill.up.sql
-- replaces: 20261204124952_issue_sessions_fill.up.sql sha256:f89e38779cdf3f080d8d5d0d5e9339c7c5e8cf5c2a25a88cf2bd0ffae50ac75f
-- replaces: 20261204124952_issue_sessions_fill.up.sql sha256:0f84bd46d97b64fc4261592cfd8f421f1064f387bf7e315ae46077cb71a4e63a
--
-- The fill of 20261204124950's issue_sessions for the events stored before 20261204124951's
-- triggers went live, represented as one singleton progress row: the fill is owed while the row
-- is there, and (issue_key, seq) holds the last events keyset entry the fill has covered, both
-- null before the first batch (no sentinel value, so no issue_key or seq can be skipped).
--
-- The row is seeded only when public.events already holds at least one row. That condition is
-- exact: 20261204124951 committed before this migration, and its create trigger statements took
-- SHARE ROW EXCLUSIVE on events, waiting for every in-flight writer of events to finish before
-- committing. Therefore every event is either committed before the triggers and visible to this
-- exists check, or written under the triggers. Nothing deletes an event in production, so a
-- database migrated on an empty log (a fresh test database, seeder or loader) owes no fill and
-- its triggers keep issue_sessions exact from its first event (spec R5).
--
-- The exists check reads at most one row of events under ACCESS SHARE, so this migration locks no
-- existing table above ACCESS SHARE and touches issue_sessions_fill alone. The fill itself is
-- store.FillIssueSessions, a release pass that `envoy-dispatch migrate`, or a boot with
-- DISPATCH_MIGRATE_STEP off, runs after the migrations in committed batches outside every
-- migration transaction, before any reader of issue_sessions starts
-- (cmd/dispatch/release_passes.go, startup_database.go). A boot with the step on runs no fill and
-- waits until the pass is done.
create table issue_sessions_fill (
    singleton boolean primary key default true check (singleton),
    issue_key text,
    seq integer
);

insert into issue_sessions_fill (singleton)
select true
 where exists (select from public.events);
