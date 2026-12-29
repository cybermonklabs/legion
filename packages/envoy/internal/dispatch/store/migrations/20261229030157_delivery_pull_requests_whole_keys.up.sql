-- The head and base a delivery row's commit keys were read at, and the keys' version, where they
-- came from a read of the merged pull request's whole history: the head commit's SHA, the base
-- branch's name, and the whole-read version (wholeHistoryKeysVersion, the parser's version
-- negated). A delivery step that read the whole history writes the three on each spelling of the
-- pull request whose attribution_commit_keys and attribution_commit_trailer_keys are that read's
-- (delivery.markWholeKeys). A head-row write that finds no head row holding commit keys at its
-- merged head and base takes those two columns only where all three match (delivery.storedCommitKeys),
-- so a head row that comes to exist after the delivery step is credited from the whole history and
-- not from GitHub's 250-commit list.
--
-- The trigger writes the three null when an update changes either keys column and leaves the three
-- as they were, so a write of keys from any other read, by this release or by the release before,
-- which names no such column, leaves no mark that its keys do not bear. An insert that names none
-- of them stores them null. The trigger fires for updates that name a keys column, and compares two
-- arrays and three scalars of the row.
--
-- No stored row is filled: a row with no version matches no head, which is the answer the release
-- before gives. Nullable columns with no default and no constraint are a catalog change that
-- refuses and rewrites no row, under delivery_pull_requests' ACCESS EXCLUSIVE lock for milliseconds,
-- and the trigger's creation takes SHARE ROW EXCLUSIVE on it as briefly. The release before neither
-- reads nor writes the columns: its inserts and updates name their columns.
-- An image rollback leaves the columns and the trigger in place; the trigger then clears the mark
-- of each row whose keys that release writes, so no down migration is needed.
-- dispatch_reader reads the three columns, since none holds a credential.
alter table delivery_pull_requests
    add column attribution_keys_head text,
    add column attribution_keys_base text,
    add column attribution_keys_version integer;

create function delivery_pull_requests_whole_keys_follow() returns trigger
language plpgsql as $$
begin
    if (new.attribution_commit_keys, new.attribution_commit_trailer_keys)
            is distinct from (old.attribution_commit_keys, old.attribution_commit_trailer_keys)
        and (new.attribution_keys_head, new.attribution_keys_base, new.attribution_keys_version)
            is not distinct from (old.attribution_keys_head, old.attribution_keys_base, old.attribution_keys_version) then
        new.attribution_keys_head := null;
        new.attribution_keys_base := null;
        new.attribution_keys_version := null;
    end if;
    return new;
end
$$;

create trigger delivery_pull_requests_whole_keys_follow
    before update of attribution_commit_keys, attribution_commit_trailer_keys on delivery_pull_requests
    for each row execute function delivery_pull_requests_whole_keys_follow();

grant select (attribution_keys_head, attribution_keys_base, attribution_keys_version) on public.delivery_pull_requests to dispatch_reader;
