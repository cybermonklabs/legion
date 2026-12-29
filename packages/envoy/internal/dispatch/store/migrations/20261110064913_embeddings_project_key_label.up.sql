-- replaces: 20261110064913_embeddings_project_key_label.up.sql sha256:7657bf5ca360adadc76a4a4cb34b3f8308d57e16a5e3e9708092d79e8e7ee8a3
-- replaces: 20261110064913_embeddings_project_key_label.up.sql sha256:71b95b7f1f171792d08d10e82b979b7662d0a1766e394acd2c71b6f8ed0dee09
-- replaces: 20261110064913_embeddings_project_key_label.up.sql sha256:e24107bbfa84e0e2a230ac4cab2df897ce1f4cc5ef3a0cd66ad3c20c1d8b881e
create function embeddings_label_project_key() returns trigger language plpgsql as $$
begin
  if new.project_key is null then
    new.project_key := embeddings_owner_project_key(new.kind, new.id);
  end if;
  return new;
end;
$$;

create trigger embeddings_project_key_label before insert on embeddings
  for each row execute function embeddings_label_project_key();
