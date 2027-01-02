-- A live or pending operator permit needs its original-mailbox recheck after rollback.
do $$
begin
    raise exception 'historical mail custody downgrade cannot preserve the operator quarantine provenance'
        using errcode = '55000';
end
$$;
