-- 20270102061500_session_closed_to.up.sql: whether a token that only names an agent may name this one.
--
-- A token that Dispatch made proves no agent. It names one, and that is a use: it can take the agent from its person and it
-- opens the agent to the projects of the token. Between two full members it stays so. Where the token's person or the agent's
-- recorded person is a limited member, only an agent that nobody else has used may be named.
--
-- A sign-in of the agent itself decides before any use does: the newest person in session_owners may name it, and nobody else.
-- An agent whose row names nobody was used by several people or by a credential of no person, or before the row was made. For a
-- limited member it is somebody else's. A row that stands for the listener's list alone is no use (dispatch_session_recorded).
--
-- The function runs as the tables' owner, because a request does not see the row of an agent that is hidden from its reader, and
-- such a row must not read as an agent that nobody used. It gives back one boolean that is never null.
--
-- This makes one function. It neither reads nor locks any table.
create function public.dispatch_session_closed_to(session_id text, login text) returns boolean
language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
begin atomic
    select case
        when $2 <> '' and exists (select from public.session_owners tied where tied.session_id = $1) then
            public.dispatch_session_of_another($1, $2)
        when exists (select from public.people asking where asking.email = $2 and asking.member_kind is distinct from 'full') then
            not exists (select from public.agent_sessions held where held.id = $1 and held.person = $2)
            and (public.dispatch_session_recorded($1)
                or exists (select from public.events e where e.actor ->> 'kind' = 'session' and e.actor ->> 'id' = $1)
                or exists (select from public.events e where e.actor -> 'act' ->> 'session' = $1))
        else exists (
            select from public.agent_sessions held join public.people known on known.email = held.person
            where held.id = $1 and held.person <> $2 and known.member_kind is distinct from 'full')
    end;
end;
revoke all on function public.dispatch_session_closed_to(text, text) from public;
grant execute on function public.dispatch_session_closed_to(text, text) to dispatch_app;
