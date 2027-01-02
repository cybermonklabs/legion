-- No request calls dispatch_meaning_owners_queued: search_texts_copied, its only caller, reads the copies in
-- meaning_vectors, which are closed to requests, and so runs as the tables' owner. Only the right of one function changes,
-- which locks no table.
revoke execute on function public.dispatch_meaning_owners_queued(text) from dispatch_app;
