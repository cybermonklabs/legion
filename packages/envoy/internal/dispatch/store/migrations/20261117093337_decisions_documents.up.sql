-- 20261117093337_decisions_documents.up.sql — each issue's decisions document that stands.
--
-- The decisions step (docs.DecisionStep, its third phase) restores the
-- answered asks an agent moved out of an issue's spec and converts every section of the issue's
-- decisions.md into a node, then retires that document (docs.RetireDocument). It finds the
-- documents it owes that work through this one function, and so do its count of what it owes,
-- the census's lines and the two commands that run it by hand (graphcensus.ReadRestoreWork).
-- refs.DecisionsDocumentOf spells the same predicate over bare table names for present reads,
-- through refs.RetiredOwedAgain, whose three terms this function spells the same, each on one
-- line below. At a past cut refs.DecisionsDocumentOf omits the update and checkpoint tests: those
-- tables keep no history the cut can read. Its version test there reads the artifacts,
-- retirements and versions shadows, by the version mark where the retirements shadow answers one
-- and by times where it does not.
--
-- decisions_documents() answers (id, issue_key, ref_key) of each document of an issue that plays
-- the role decisions or has no role and uses the legacy slug decisions-md. It leaves retired
-- documents out unless the newest version, the one probe of (artifact_id, number) it reads, is
-- numbered above the retirement's version mark (refs.RetiredOwedAgain says why the mark is
-- exact), a content-changing update is above the retirement's update mark, or a prune checkpoint
-- is above that mark. Both marks cover the step's own version and updates.
-- A project's document and a file are neither.
--
-- Rolling deploy. A new function and nothing else: it writes no row, reads no row while it
-- applies (a sql function's body is checked against the catalog, not run), and changes no table.
-- The release before this one names no decisions_documents, so nothing it runs changes. Rolling
-- back past this migration is an image rollback alone; the function left behind is called by
-- nothing that release runs. The root's own pull request drops it, one release later, with the
-- step that calls it.
-- kept for one release: decisions-documents-fn
create function decisions_documents()
  returns table (id uuid, issue_key text, ref_key text)
  language sql stable
  as $$
    select a.id, a.issue_key, a.ref_key
    from artifacts a
    where a.issue_key is not null and a.kind = 'doc'
      and (a.role = 'decisions' or (a.role is null and a.slug = 'decisions-md'))
      and not exists (
        select 1 from artifact_retirements r where r.artifact_id = a.id
          and (
            (select v.number from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1) > r.versions_through
            or exists (select 1 from doc_updates u where u.artifact_id = r.artifact_id and u.version > r.updates_through and u.content_changed)
            or exists (select 1 from doc_checkpoints c where c.artifact_id = r.artifact_id and c.ceiling > r.updates_through)
          ) is not true
      )
  $$;
