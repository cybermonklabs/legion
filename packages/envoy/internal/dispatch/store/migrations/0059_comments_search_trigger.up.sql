-- replaces: 0059_comments_search_trigger.up.sql sha256:2c7b39e5f44400c960e82a48b2ab1b28e52dba8659638a82ea89a35af4ef21b9
-- replaces: 0059_comments_search_trigger.up.sql sha256:a24f64b857641a80150a72fd7e40250084fbc601d503fb1243ce925f0766cb69
-- replaces: 0059_comments_search_trigger.up.sql sha256:846366f122454bdc9ceeca81015e41d8a9f13ae3f388ff20112c852d7140b64c
alter table comments alter column search drop expression;
create function comments_search() returns trigger language plpgsql as $$
begin
  new.search := to_tsvector('english', search_text(new.body));
  return new;
end $$;
create trigger comments_search before insert or update of body on comments
  for each row execute function comments_search();
