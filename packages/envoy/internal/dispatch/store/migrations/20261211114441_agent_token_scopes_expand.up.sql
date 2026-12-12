-- Expand person into granular scopes while both releases share the token tables.
-- Earlier builds read and write person; this release reads and writes the granular scopes.
-- Each table expands person into its own set, listed once and read by its backfill and trigger:
-- agent_tokens into the writing expansion set, the ten resource scopes and issue-create
-- (agent_token_writing_scopes()), and agent_read_tokens into the ten resource scopes alone
-- (agent_token_granular_scopes()). Backfill each person row by appending only its missing
-- expansion scopes, keeping the original array, other grants, revocation and metadata. A row
-- without person, including an empty, p0-only or issue-create-only row, gains nothing.
--
-- The triggers keep both shapes on later inserts and scope updates: person adds the table's
-- whole expansion set, and only that whole set adds person. The one trigger function reads its
-- table's list by tg_table_name. In agent_tokens the ten resource scopes without issue-create add
-- neither person nor issue-create, because an earlier build would read that person as create
-- authority the row lacks, and a set holding issue-create but missing any resource scope adds no
-- person. A partial set implies neither. The backfill and triggers grant neither approve nor p0,
-- and agent_read_tokens never gains issue-create. Metadata-only updates do not fire the triggers.
--
-- Replace each check under its existing name in one ALTER before writing a new scope. NOT VALID
-- avoids a validation scan but enforces the wider check on every subsequent insert or update.
-- The writing check admits the ten resource scopes, approve, p0, issue-create and person, and no
-- longer requires person for approve. The read-only check admits read, the ten resource scopes
-- and person; it still requires read and refuses approve, p0 and issue-create. Only the writing
-- table has a default: the ten resource scopes, approve and issue-create, never p0. Its trigger
-- appends person so an earlier build can read that token too.
--
-- The next release's contraction, after no earlier build needs person, drops the triggers
-- agent_tokens_scopes_expand and agent_read_tokens_scopes_expand, then the shared trigger
-- function agent_token_scopes_expand() and the list functions agent_token_writing_scopes() and
-- agent_token_granular_scopes(). It removes the stored person words and replaces
-- agent_tokens_scopes_check and agent_read_tokens_scopes_check with narrowed checks, dropping and
-- adding each in one ALTER so neither table is ever left unchecked.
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

create function agent_token_writing_scopes() returns text[]
language sql immutable as $$
    select agent_token_granular_scopes() || array['issue-create'];
$$;

alter table agent_tokens
    -- squawk-ignore ban-drop-constraint
    drop constraint agent_tokens_scopes_check,
    add constraint agent_tokens_scopes_check
        check (scopes <@ array[
            'inbox', 'asks', 'messages', 'people', 'subscribers',
            'documents', 'comments', 'credentials', 'claims', 'results',
            'approve', 'p0', 'issue-create', 'person'
        ]) not valid,
    alter column scopes set default array[
        'inbox', 'asks', 'messages', 'people', 'subscribers',
        'documents', 'comments', 'credentials', 'claims', 'results',
        'approve', 'issue-create'
    ];

alter table agent_read_tokens
    -- squawk-ignore ban-drop-constraint
    drop constraint agent_read_tokens_scopes_check,
    add constraint agent_read_tokens_scopes_check
        check (scopes <@ array[
            'read', 'inbox', 'asks', 'messages', 'people', 'subscribers',
            'documents', 'comments', 'credentials', 'claims', 'results', 'person'
        ] and 'read' = any(scopes)) not valid;

update agent_tokens
set scopes = scopes || array(
    select expanded.scope
    from unnest(agent_token_writing_scopes()) with ordinality as expanded(scope, position)
    where not (scopes @> array[expanded.scope])
    order by expanded.position
)
where scopes @> array['person'] and not (scopes @> agent_token_writing_scopes());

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
    expansion constant text[] := case tg_table_name
        when 'agent_tokens' then agent_token_writing_scopes()
        when 'agent_read_tokens' then agent_token_granular_scopes()
    end;
begin
    if new.scopes @> array['person'] then
        if not (new.scopes @> expansion) then
            new.scopes := new.scopes || array(
                select expanded.scope
                from unnest(expansion) with ordinality as expanded(scope, position)
                where not (new.scopes @> array[expanded.scope])
                order by expanded.position
            );
        end if;
    elsif new.scopes @> expansion then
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
