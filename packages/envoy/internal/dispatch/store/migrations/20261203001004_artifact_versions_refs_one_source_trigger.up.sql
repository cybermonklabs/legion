-- 20261203001004_artifact_versions_refs_one_source_trigger.up.sql
-- Every document version any build writes owes its document an index with the one-source rule
-- 20261203001000 adds (refs_one_source_owed and refs_one_source_owe_version): a build that
-- predates the rule indexes the version's text with the rule it knows, which writes back the
-- edges of a key in code and of an ask opener's answer. An image or file version carries no
-- markdown and owes nothing, which is 20261117025904's and 20261103205041's predicate.
-- A version this build writes with its rendering indexes its own text and its blocks in the same
-- transaction, which settles the document's row after every insert that index made
-- (refs.replaceRefs). One it writes with no rendering leaves its blocks to the block index, and
-- the row stays owed until this build's index of the document settles it. So only a version an
-- older build writes, or one whose blocks this build has not yet indexed, stays owed.
-- Its own migration, so the transaction holds artifact_versions' lock alone (20261117025904's
-- precedent).
create trigger artifact_versions_refs_one_source_owed after insert on artifact_versions
  for each row when (new.markdown is not null) execute function refs_one_source_owe_version();
