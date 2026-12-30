-- A reference supplied separately from the question is editable independently of its text.
create table public.ask_question_refs (
  ask_id uuid primary key references public.asks(id) on delete cascade,
  target text not null,
  footer_at bigint
);

grant select (ask_id, target, footer_at) on public.ask_question_refs to dispatch_reader;
