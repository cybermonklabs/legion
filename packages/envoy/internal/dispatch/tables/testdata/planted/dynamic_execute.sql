-- Planted fixture: Dispatch ships no function with a dynamic EXECUTE.
create function planted_dynamic_execute(value text) returns void
language plpgsql as $$
begin
  execute value;
end;
$$;
