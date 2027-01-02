-- 20270102040004_route_roster_unreadable_roles.up.sql
--
-- route_roster.unreadable_roles is each role whose holder Envoy's role service could not read at the last
-- read of the list, and that no session of the list is known to hold. The route of such a role reads
-- unknown. It counts only while unreadable_sent_at is the row's sent_at: a build before this one replaces
-- the list and leaves both columns as they are.
--
-- Expand only: nullable columns with no default, which rewrite no row. The release before this one
-- neither reads nor writes them, so rolling back past this migration is an image rollback alone.
alter table route_roster
    add column unreadable_roles text[],
    add column unreadable_sent_at timestamptz;

grant select (unreadable_roles, unreadable_sent_at) on route_roster to dispatch_reader;
