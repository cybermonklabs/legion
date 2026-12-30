-- replaces: 0057_issues_search_trigger.up.sql sha256:e17c8f5080413992c47e9edc1651fcbe0b01daf0239e08c6b5f17b111f70b1c6
-- replaces: 0057_issues_search_trigger.up.sql sha256:2b53ddb4ec5dd44490da92f842bde20b9fe79b6414884ed82ed8c36811b45f89
-- replaces: 0057_issues_search_trigger.up.sql sha256:c44cc7f79c3672056080b43b2cecc260114f479ee039c45fe4eae23bd91f0662
alter table issues alter column search drop expression;
create function issues_search() returns trigger language plpgsql as $$
begin
  new.search := setweight(to_tsvector('english', search_text(new.key)), 'A')
             || setweight(to_tsvector('english', search_text(new.title)), 'A');
  return new;
end $$;
create trigger issues_search before insert or update of key, title on issues
  for each row execute function issues_search();
