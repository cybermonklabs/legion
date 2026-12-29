-- replaces: 0088_issues_title_lexemes.up.sql sha256:41fd6072e4e1df75306edf5b1a89fca30fdc419520aac542f6242d0de21f12d2
-- replaces: 0088_issues_title_lexemes.up.sql sha256:59dd863557c638b7314f18d6ac249ab988b790229f7ead68e7e6ae2d7cf7a420
-- replaces: 0088_issues_title_lexemes.up.sql sha256:cbcb5a9a5fad3381bdb6e004026ea9a7dd9315e8ef9bb32bb79103c5e057fd9d
-- replaces: 0088_issues_title_lexemes.up.sql sha256:a9050bebd2f90022235f547b2e669e410c8f632625308a52b86c7ba278fa621a
-- replaces: 0088_issues_title_lexemes.up.sql sha256:8af5207bde1e40a688be756398ade7eed847d9e68eb7e176dabee9b2365e651b
alter table issues add column title_lexemes text[] not null default '{}';

create function title_lexemes(title text) returns text[]
language sql immutable as $$
  select tsvector_to_array(search_vector('', search_text(title)))
$$;

create or replace function issues_search() returns trigger language plpgsql as $$
begin
  new.search := setweight(search_vector(search_text(new.key), search_text(new.title)), 'A');
  new.title_lexemes := title_lexemes(new.title);
  return new;
end $$;
