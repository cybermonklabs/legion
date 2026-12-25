CREATE OR REPLACE FUNCTION public.ask_search_suffix(options jsonb, answer jsonb)
 RETURNS text
 LANGUAGE sql
 IMMUTABLE PARALLEL SAFE
AS $function$
  select coalesce((
    select string_agg(concat_ws(' ', option->>'label', option->>'description'), ' ')
    from jsonb_array_elements(
      case when jsonb_typeof(options) = 'array' then options else '[]'::jsonb end
    ) as option
  ), '') || ' ' || coalesce(answer->>'text', '') || ' ' || coalesce((
    select string_agg(selected, ' ')
    from jsonb_array_elements_text(
      case when jsonb_typeof(answer->'selected') = 'array' then answer->'selected' else '[]'::jsonb end
    ) as selected
  ), '')
$function$
