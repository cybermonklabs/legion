-- Older operator builds can release an audit-only copy after its ordinary ACK.
do $$
begin
    raise exception 'historical mail custody downgrade cannot preserve quarantine authority'
        using errcode = '55000';
end
$$;
