CREATE OR REPLACE FUNCTION public.issues_open_notify()
 RETURNS trigger
 LANGUAGE plpgsql
AS $function$
begin
  perform pg_notify('dispatch_issue_open_changed', new.key);
  return null;
end $function$
