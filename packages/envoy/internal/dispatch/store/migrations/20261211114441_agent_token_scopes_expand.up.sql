-- Expand person into granular scopes while both releases share the token tables.
-- Earlier builds read and write person; this release reads and writes the ten granular scopes.
-- Backfill each person row by appending only its missing granular scopes, keeping the original
-- array, other grants, revocation and metadata. The triggers keep both shapes on later inserts
-- and scope updates: person implies the ten, and all ten imply person. A partial set implies
-- neither. The backfill and triggers grant neither approve nor p0. Metadata-only updates do not
-- fire the triggers.
--
-- Replace each check under its existing name in one ALTER before writing a new scope. NOT VALID
-- avoids a validation scan but enforces the wider check on every subsequent insert or update.
-- The writing table no longer requires person for approve. The read-only table still requires
-- read and refuses approve and p0. Only the writing table has a default: the ten plus approve;
-- its trigger appends person so an earlier build can read that token too.
--
-- The next release's contraction, after no earlier build needs person, drops the triggers
-- agent_tokens_scopes_expand and agent_read_tokens_scopes_expand, then the shared trigger
-- function agent_token_scopes_expand() and the list function agent_token_granular_scopes().
-- It removes the stored person words and replaces agent_tokens_scopes_check and
-- agent_read_tokens_scopes_check with narrowed checks, dropping and adding each in one ALTER
-- so neither table is ever left unchecked.
--
-- Each ALTER is a catalog change and takes ACCESS EXCLUSIVE. Those locks last until this
-- transaction commits, including both token backfills and the remaining DDL: reads and writes
-- wait for that work, and the lock hold grows with the token rows scanned and updated.
-- The runner supplies the transaction, its lock timeouts and lock-timeout retry budget, and
-- the five-minute per-statement timeout. A timeout rolls the whole migration back.
create function agent_token_granular_scopes() returns text[]
language sql immutable as $$
    select array[
        'inbox', 'asks', 'messages', 'people', 'subscribers',
        'documents', 'comments', 'credentials', 'claims', 'results'
    ];
$$;

alter table agent_tokens
    drop constraint agent_tokens_scopes_check,
    add constraint agent_tokens_scopes_check
        check (scopes <@ array[
            'inbox', 'asks', 'messages', 'people', 'subscribers',
            'documents', 'comments', 'credentials', 'claims', 'results',
            'approve', 'p0', 'person'
        ]) not valid,
    alter column scopes set default array[
        'inbox', 'asks', 'messages', 'people', 'subscribers',
        'documents', 'comments', 'credentials', 'claims', 'results', 'approve'
    ];

alter table agent_read_tokens
    drop constraint agent_read_tokens_scopes_check,
    add constraint agent_read_tokens_scopes_check
        check (scopes <@ array[
            'read', 'inbox', 'asks', 'messages', 'people', 'subscribers',
            'documents', 'comments', 'credentials', 'claims', 'results', 'person'
        ] and 'read' = any(scopes)) not valid;

update agent_tokens
set scopes = scopes || array(
    select expanded.scope
    from unnest(agent_token_granular_scopes()) with ordinality as expanded(scope, position)
    where not (scopes @> array[expanded.scope])
    order by expanded.position
)
where scopes @> array['person'] and not (scopes @> agent_token_granular_scopes());

update agent_read_tokens
set scopes = scopes || array(
    select expanded.scope
    from unnest(agent_token_granular_scopes()) with ordinality as expanded(scope, position)
    where not (scopes @> array[expanded.scope])
    order by expanded.position
)
where scopes @> array['person'] and not (scopes @> agent_token_granular_scopes());

create function agent_token_scopes_expand() returns trigger language plpgsql as $$
declare
    granular_scopes constant text[] := agent_token_granular_scopes();
begin
    if new.scopes @> array['person'] then
        if not (new.scopes @> granular_scopes) then
            new.scopes := new.scopes || array(
                select expanded.scope
                from unnest(granular_scopes) with ordinality as expanded(scope, position)
                where not (new.scopes @> array[expanded.scope])
                order by expanded.position
            );
        end if;
    elsif new.scopes @> granular_scopes then
        new.scopes := array_append(new.scopes, 'person');
    end if;
    return new;
end;
$$;

create trigger agent_tokens_scopes_expand
before insert or update of scopes on agent_tokens
for each row execute function agent_token_scopes_expand();

create trigger agent_read_tokens_scopes_expand
before insert or update of scopes on agent_read_tokens
for each row execute function agent_token_scopes_expand();
