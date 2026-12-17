-- Control D of slice rm1, never merged: a function that calls attribution_database_refusal() from
-- a body kept as a string, which pg_depend does not record.
create function public.control_refusal_caller() returns text
language plpgsql
as $$
begin
  return attribution_database_refusal();
end
$$;
