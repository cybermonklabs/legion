CREATE OR REPLACE FUNCTION public.events_session_title()
 RETURNS trigger
 LANGUAGE plpgsql
AS $function$
begin
  insert into session_titles (session_id, title, titled_at)
  values (new.actor->>'id', new.actor->'origin'->>'session_title', new.created_at)
  on conflict (session_id) do update
     set title = excluded.title, titled_at = excluded.titled_at
   where excluded.titled_at > session_titles.titled_at;
  return null;
end;
$function$
