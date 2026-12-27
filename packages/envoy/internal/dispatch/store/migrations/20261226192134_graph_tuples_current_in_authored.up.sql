-- pgmigrate:non-transactional
create index concurrently if not exists graph_tuples_current_in_authored
  on public.graph_tuples (to_kind, to_id, kind, from_kind, from_id, seq desc)
  include (at, legacy_source_seq, asserted)
  where (to_kind in ('artifact', 'ask', 'ask_block', 'block', 'comment', 'comment_block', 'component', 'constraint',
                     'interaction', 'issue', 'lens', 'lens_block', 'lens_kind', 'message', 'message_block', 'page',
                     'person', 'result', 'risk', 'role', 'session')
     and ((not (from_kind = 'block' and from_id like 'lens/%')
           and (kind in ('changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by')
                or (kind in ('part_of', 'authored_by') and from_kind in ('interaction', 'lens', 'risk', 'constraint'))))
          or (from_kind = 'block' and kind = 'in_document')
          or (from_kind = 'block' and kind <> 'part_of')
          or (from_kind = 'comment' and kind in ('anchored_to', 'owned_by'))
          or (from_kind = 'ask' and kind in ('anchored_to', 'owned_by'))
          or (from_kind = 'ask' and kind = 'followed_by')
          or (from_kind = 'ask' and kind = 'shaped')
          or (from_kind = 'block' and from_id like 'lens/%'
              and kind in ('part_of', 'authored_by', 'changed_by_run', 'has_kind', 'triggered_by', 'constrained_by', 'prevented_by'))))
     or (from_kind in ('requirement', 'check') and kind = 'of_issue' and to_kind = 'issue')
     or (from_kind = 'check' and kind = 'serves' and to_kind = 'requirement');
