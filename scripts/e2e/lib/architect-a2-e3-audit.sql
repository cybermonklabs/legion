create table e3_delivery_bindings (
  issue_key text not null,
  record_revision bigint not null,
  pull_requests jsonb not null,
  primary key (issue_key, record_revision)
);

create function audit_e3_delivery_binding() returns trigger language plpgsql as $$
begin
  insert into e3_delivery_bindings values (new.issue_key, new.record_revision, new.pull_requests);
  return new;
end;
$$;

create trigger audit_e3_delivery_binding after insert or update of record_revision on work_delivery_sets
  for each row execute function audit_e3_delivery_binding();
