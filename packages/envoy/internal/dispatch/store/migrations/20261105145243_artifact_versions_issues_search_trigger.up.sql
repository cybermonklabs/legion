-- 20261105145243_artifact_versions_issues_search_trigger.up.sql
-- replaces: 20261105145243_artifact_versions_issues_search_trigger.up.sql sha256:44baf1b23bde4c5fe03b56922cbcf298d485dc0c7213070cb844714be94ff1cb
-- Keeps 20261105145242's issue keyword vector current: a new version of an issue's primary
-- document re-indexes that issue, so a word a spec gains is found from the write that adds it.
-- 0140's shape, which enqueues the issue's embedding from the same event, for the same reason the
-- issues trigger cannot do this itself: 0057's trigger reads an update of the issue's key or its
-- title, and a spec edit writes neither.
--
-- A function and a trigger and nothing else, as 20261101182454 is. Separating this catalog work
-- from 20261105145242's stored-row re-index holds artifact_versions' SHARE ROW EXCLUSIVE alone:
-- a version write waits for the commit, while a read does not. artifact_versions measured
-- 5.2 GiB when this migration was written.
--
-- It is the second of the two, so that a version an older build writes between the two commits
-- meets no function the database does not have yet; what it costs is that such a version does not
-- re-index its issue, which the next write of that document does.
--
-- `when (new.markdown is not null)` for 20261101182454's reason: a version with no markdown is an
-- image or a file upload, never a spec, and the guard keeps the trigger off every such write.
--
-- The update takes the issue's row, in the transaction's write phase: the trigger fires on the
-- version's insert. Writers of an issue's documents serialize on the issue's owner lock first
-- (docs/service.go, lockArtifactOwner), a transaction advisory lock that takes no row, and the
-- event the same transaction appends takes the same row in the same mode (events.Broker,
-- lockEventOwner), so the trigger adds no lock a write of the issue does not already take. A
-- project document's artifact names no issue, so the join finds none and the trigger writes
-- nothing.
--
-- Writing search fires 20261101182522's issues_search_term_queue, which is what should happen: the
-- issue's vector changed, and the related-terms refresh must count it again. Since 20261201082432
-- it also fires issues_search_items_queue, which reads an update of search too and queues the
-- issue for a write of its search_items row. No other trigger of issues reads an update of search:
-- 0057's reads an update of the key or the title, and 0073's an update of the title.
--
-- Together with `20261105145242_issues_search_spec`, this migration puts the primary document in
-- the issue's keyword vector (`internal/dispatch/api/search.go`), as `0140` did for the embedding.
--
-- The `artifact_versions_issues_search` trigger runs `after insert` on `artifact_versions` and uses
-- `0140`'s join to the primary artifact.
--
-- The trigger runs only on versions written after it.
-- replaces: 20261105145243_artifact_versions_issues_search_trigger.up.sql sha256:5e968714153006d090fc3c3f6dfc8aa596bd0a9a21e2d106279d74e74bbb9b16
-- replaces: 20261105145243_artifact_versions_issues_search_trigger.up.sql sha256:2baf01f4827ff4cbd38726ec79c546799836958e26fd2763d19a826d0c54b69b
-- replaces: 20261105145243_artifact_versions_issues_search_trigger.up.sql sha256:205041653a31de68a515bfbd721030de3ecdbd10f7ac04e62f44e21f85c6701d
create function artifact_versions_issues_search() returns trigger language plpgsql as $$
declare
  v_key text;
begin
  select i.key into v_key
  from artifacts a join issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary;
  if found then
    update issues set search = issue_search_vector(key, title, issue_embedding_spec(key))
     where key = v_key;
  end if;
  return null;
end $$;
create trigger artifact_versions_issues_search after insert on artifact_versions
  for each row when (new.markdown is not null) execute function artifact_versions_issues_search();
