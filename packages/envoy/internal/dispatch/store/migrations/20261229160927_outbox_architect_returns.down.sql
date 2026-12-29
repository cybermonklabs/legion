-- PostgreSQL cannot see which architect copies JetStream still holds.
do $$
begin
    raise exception 'architect custody downgrade requires a broker census under a publication fence'
        using errcode = '55000';
end
$$;
