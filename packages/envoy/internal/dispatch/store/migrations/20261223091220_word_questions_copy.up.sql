-- 20261223091220_word_questions_copy.up.sql
--
-- The copy of each question whose answer is a moved post within word_questions: each row answering
-- message:<id> gives a row answering comment:<id> with every column of the pair, its own serial id
-- and its own text_key, the message row's with ':comment' after it (or, for a message row that is
-- itself the twin of a comment row, the comment row's key), as the questions' mirror keys a twin
-- (20261223091126). A row answering comment:<id> of a moved post with no row answering
-- message:<id> is deleted.
--
-- It runs under the mirroring guard, reads its source rows `for share`, and writes a twin that
-- stands only where it differs, as the copy of messages does (20261223091200, whose header says
-- why); a row that holds the twin's key but answers another post is left as it is. The statements
-- take ROW EXCLUSIVE on word_questions and each source row lock. Half a second, shorter than
-- deadlock_timeout, makes a lock cycle with a base transaction end as a lock timeout (55P03), which
-- the runner retries within its budget (internal/pgmigrate/doc.go). The release before this one
-- reads a comment:<id> answer as it reads any comment's.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

insert into word_questions as c (source, text_key, event_id, person, project, written_at, day, kind, answers, verdict,
                                 words, model, state, attempts, next_attempt_at, last_error, created_at)
select q.source, case when q.text_key like '%:message' then left(q.text_key, -8) else q.text_key || ':comment' end,
       q.event_id, q.person, q.project, q.written_at, q.day, q.kind, 'comment:' || substring(q.answers from 9), q.verdict,
       q.words, q.model, q.state, q.attempts, q.next_attempt_at, q.last_error, q.created_at
from word_questions q
where q.answers like 'message:%'
for share of q
on conflict (text_key) do update set
  source = excluded.source, event_id = excluded.event_id, person = excluded.person, project = excluded.project,
  written_at = excluded.written_at, day = excluded.day, kind = excluded.kind, verdict = excluded.verdict,
  words = excluded.words, model = excluded.model, state = excluded.state, attempts = excluded.attempts,
  next_attempt_at = excluded.next_attempt_at, last_error = excluded.last_error, created_at = excluded.created_at
where c.answers = excluded.answers
  and (c.source, c.event_id, c.person, c.project, c.written_at, c.day, c.kind, c.verdict, c.words, c.model, c.state,
       c.attempts, c.next_attempt_at, c.last_error, c.created_at)
      is distinct from
      (excluded.source, excluded.event_id, excluded.person, excluded.project, excluded.written_at, excluded.day,
       excluded.kind, excluded.verdict, excluded.words, excluded.model, excluded.state, excluded.attempts,
       excluded.next_attempt_at, excluded.last_error, excluded.created_at);

delete from word_questions c
using messages m
where c.answers like 'comment:%' and m.id::text = substring(c.answers from 9)
  and not exists (select from word_questions q where q.answers = 'message:' || m.id::text);
