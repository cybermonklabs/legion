-- 20261227200614_session_owners_from_graph.up.sql — ties each session the graph recorded as
-- proved to its person.
--
-- Why it exists. A session acts for the person whose secrets-broker token proved it last
-- (access.SessionOfAnotherPerson), and Dispatch refuses a personal token of another person that
-- names it. Dispatch reads that person from session_owners, which a verification of a
-- broker-issued token has written since 20261121130000's later slice (access.TieSession), unless
-- the verifying process remembered the same tie already (recordSessionToken): a process ties a
-- session at its first proof there and again after it forgets. A session no broker token has
-- presented since then has no row, so any person's token could name it, though the graph already
-- holds whose it is: each write a broker token proved records the session's alias_of tuple to the
-- token's person (graphstore.aliases). This migration writes those ties.
--
-- What it writes. One row for each session and person whose newest alias_of tuple from the session
-- to the person stands (asserted), dated at that tuple. Write a missing pair as history, or one
-- already recorded if its graph proof is later than the newest stored tie to a different person.
-- The older writer kept only the first tie for each pair, so it could miss a return to an earlier
-- owner. A retracted pair writes nothing, and an older graph proof cannot override a newer live tie.
--
-- What it reads and locks. It reads graph_tuples' entries into person nodes through
-- graph_tuples_as_of_in (to_kind, to_id, kind, ...), and session_owners through
-- session_owners_pair; it takes ACCESS SHARE on graph_tuples and ROW EXCLUSIVE on
-- session_owners, which neither a read nor a write of either table waits on, and holds them to its
-- commit. A tie a broker token writes meanwhile is a pair the next run of TieSession finds.
--
-- Rollback. The previous release reads session_owners as this one writes it, so an image rollback
-- alone rolls back; the rows stay, each a tie a broker token proved.
insert into public.session_owners (session_id, login, first_at)
select proved.from_id, proved.to_id, proved.at
from (
	select distinct on (t.from_id, t.to_id) t.from_id, t.to_id, t.at, t.asserted
	from public.graph_tuples t
	where t.to_kind = 'person' and t.kind = 'alias_of' and t.from_kind = 'session'
		and t.from_id <> '' and t.to_id <> ''
	order by t.from_id, t.to_id, t.seq desc
) proved
where proved.asserted
	and (
		not exists (
			select 1 from public.session_owners tied
			where tied.session_id = proved.from_id and tied.login = proved.to_id
		)
		or exists (
			select 1 from (
				select tied.login, tied.first_at
				from public.session_owners tied
				where tied.session_id = proved.from_id
				order by tied.first_at desc fetch first row with ties
			) newest
			where newest.login <> proved.to_id and newest.first_at < proved.at
		)
	);
