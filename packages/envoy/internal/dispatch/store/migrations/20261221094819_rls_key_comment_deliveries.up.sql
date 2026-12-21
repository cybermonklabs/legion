create trigger comment_deliveries_keys before insert or update of comment_id on public.comment_deliveries
  for each row execute function public.dispatch_keys_from_comment();
