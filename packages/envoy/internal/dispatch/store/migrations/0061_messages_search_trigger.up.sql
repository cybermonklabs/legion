-- replaces: 0061_messages_search_trigger.up.sql sha256:cd02216042a294f363b28d06303cfc6479ad8ee63462d304b0ed29788685a2ef
-- replaces: 0061_messages_search_trigger.up.sql sha256:1529743f1d9401caa8068105f68e811c714cac137897211ab2b436c8dcabea94
-- replaces: 0061_messages_search_trigger.up.sql sha256:9befc3b9aa56ae6cd79acf53046bcffd9cd4b008cc929f03391328635d8a8131
alter table messages alter column search drop expression;
create function messages_search() returns trigger language plpgsql as $$
begin
  new.search := to_tsvector('english', search_text(new.body));
  return new;
end $$;
create trigger messages_search before insert or update of body on messages
  for each row execute function messages_search();
