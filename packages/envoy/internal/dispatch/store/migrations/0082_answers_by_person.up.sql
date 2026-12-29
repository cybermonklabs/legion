-- replaces: 0082_answers_by_person.up.sql sha256:21d3bd404ac17e0151e50664b4786cacdd2eeca1779604658bc480105e35f143
-- replaces: 0082_answers_by_person.up.sql sha256:40aba674e3fc7d1c91bdefdbad0cd9db43cfbfffb970881f912930b0d973d992
-- replaces: 0082_answers_by_person.up.sql sha256:3c5c81746bff34ffb79d696b039770bd1417c3f8f26592a27c19f74f3b33c748
create index events_ask_answered_by_user
  on events ((actor->>'id'), created_at desc, id desc)
  where type = 'ask.answered' and actor->>'kind' = 'user';
create index comments_ask_replies_by_user
  on comments ((author->>'id'), created_at desc, id desc)
  where ask_id is not null and author->>'kind' = 'user';
