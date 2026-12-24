-- 20261224182454_user_threads_login_canonical.up.sql — user_threads_login gives a login the form
-- model.CanonicalLogin gives it in Go.
--
-- The reads that bind the caller bind model.CanonicalLogin's form (api's answers, replies, reviews
-- and the Inbox's user_threads rows), and the graph census compares with nodes the Go writer named
-- in that form, while 0095's body lowered every letter and trimmed the ASCII white space alone.
-- So a login holding U+212A KELVIN SIGN was read as the k of another person's login, and one
-- padded with U+00A0 NO-BREAK SPACE as nobody's. The body now trims every character Go's
-- unicode.IsSpace reports (the set fold.WhiteSpaceSQL spells) and lowers the ASCII letters alone,
-- as fold.Login does; api's TestUserThreadsLoginReadsALoginAsCanonicalLoginDoes holds the two to
-- one answer. Every ASCII login keeps the answer it had.
--
-- The release before calls this function too, and gets the same answer for every ASCII login.
-- A user_threads row keyed before keeps its key. No index is built on the function. Replacing a
-- function's body takes no lock on a table.
--
-- The worker must rebuild stored backlink counts even for asks whose links no one edits.
create or replace function user_threads_login(p_author_id text) returns text
  language sql immutable as $$
    select translate(
      btrim(p_author_id, E'\t\n\x0b\f\r \u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000'),
      'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
  $$;

select public.backlink_mark_pending('everything', array['']);
