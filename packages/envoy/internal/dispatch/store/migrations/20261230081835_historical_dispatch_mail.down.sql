-- PostgreSQL cannot prove the old broker writers are fenced or preserve terminal delivery across a downgrade.
do $$
begin
    raise exception 'historical mail custody downgrade requires broker evidence and preservation of the delivery ledger'
        using errcode = '55000';
end
$$;
