-- replaces: 0145_events_person_words.up.sql sha256:247d726fbcb42172c7a941f329e58031f5d73e66f0dbe139b7451b8ecc6b9eb4
-- replaces: 0145_events_person_words.up.sql sha256:71baf46a23d3e89114418b26c3f12a11c6a9c065c6bb9d19e8716103945625df
-- replaces: 0145_events_person_words.up.sql sha256:39fc730b99aa9e834ec86bb670b584e867d88af41919c66bfcafceb8edb0a531
-- replaces: 0145_events_person_words.up.sql sha256:87c5ee665e71be8c33c8595a6cd677b8002194f34c07fac7a36da09023df901f
-- replaces: 0145_events_person_words.up.sql sha256:d526d1e1956e2b381a70a4decfa5cf8ef63cf7fe556577d5251ac4feb6b8deda
create index events_person_words on events (created_at desc, id desc)
  where actor->>'kind' = 'user'
    and type in ('ask.answered', 'comment.created', 'message.created', 'message.answered');
