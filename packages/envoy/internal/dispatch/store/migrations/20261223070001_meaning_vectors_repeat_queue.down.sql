drop trigger meaning_vectors_repeat_delete on public.meaning_vectors;
drop trigger meaning_vectors_repeat_update on public.meaning_vectors;
drop trigger meaning_vectors_repeat_insert on public.meaning_vectors;
drop function public.meaning_vectors_queue_repeats();
drop function public.meaning_vectors_set_repeats(text, text, text, text);
drop table public.meaning_vectors_repeat_queue;
