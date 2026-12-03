-- 20261117093337_decisions_documents.up.sql — each issue's decisions document that stands.
--
-- The decisions step (docs.DecisionStep, its third phase) restores the
-- answered asks an agent moved out of an issue's spec and converts every section of the issue's
-- decisions.md into a node, then retires that document (docs.RetireDocument). It finds the
-- documents it owes that work through this one function, and so do its count of what it owes,
-- the census's lines and the two commands that run it by hand (graphcensus.ReadRestoreWork).
-- The rule is written twice: here, and in refs.DecisionsDocumentOf, which spells the same
-- predicate over artifacts and artifact_retirements by their bare names, since a statement read at
-- a past time names both through their shadows (asof) and a function's body reads the tables
-- themselves. A change to one is a change to both.
--
-- decisions_documents() answers (id, issue_key, ref_key) of each document of an issue that plays
-- the role decisions, or, for a document stored before the role existed, whose role is null and
-- whose slug is decisions-md, and that is not retired (no row in artifact_retirements): a retired
-- document holds nothing the step owes, and its retirement cleared its role, so its slug alone
-- would otherwise find it again. A document a project holds, and a file, is none.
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
      and not exists (select 1 from artifact_retirements r where r.artifact_id = a.id)
      and (a.role = 'decisions' or (a.role is null and a.slug = 'decisions-md'))
  $$;
