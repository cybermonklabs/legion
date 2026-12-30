-- replaces: 0130_comments_written_version.up.sql sha256:ea8fa4b7317b16312cbe535757d1b5fafded8bfede29807d5479eb688245dfda
-- replaces: 0130_comments_written_version.up.sql sha256:846f97b877c3f49400523cee76740b9c6e4d25deb2db32187a4fc5d5b4cbe704
-- replaces: 0130_comments_written_version.up.sql sha256:89339cdf4bc8e005e12efef753062f0b5eb5078d5b0c9cfece82c29943cebf42
alter table comments add column written_version integer;

create function comments_written_version() returns trigger language plpgsql as $$
begin
  select max(number) into new.written_version from artifact_versions where artifact_id = new.artifact_id;
  return new;
end;
$$;

create trigger comments_written_version before insert on comments
  for each row when (new.artifact_id is not null and new.anchor is null and new.written_version is null)
  execute function comments_written_version();
