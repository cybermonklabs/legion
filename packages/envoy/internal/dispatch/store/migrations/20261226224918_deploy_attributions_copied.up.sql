-- Copies the deploy attributions that stood before delivery_pull_requests had columns for them. Its
-- triggers keep every later attribution equal in both places, so after this no reader needs
-- pull_request_deploys.
do $$
begin
    while public.delivery_fill_deploys(500) > 0 loop
    end loop;
end
$$;
