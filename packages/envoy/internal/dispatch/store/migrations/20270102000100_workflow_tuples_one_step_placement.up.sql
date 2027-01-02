-- pgmigrate:non-transactional
create unique index concurrently if not exists workflow_tuples_one_step_placement
    on public.workflow_tuples (from_id)
    where from_kind = 'step' and kind = 'part_of' and to_kind = 'issue' and asserted;
