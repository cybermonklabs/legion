-- 20261230200003_comment_deliveries_acts.up.sql
--
-- An attempt of a comment records each act that an attempt of a message records, so a direct post
-- is taken, withdrawn and answered with a command's outcome as a direct message is. Each column
-- and each check is message_deliveries' own:
--
--   accepted_at, accepted_as   the one attempt of a post that its session took as its own user
--                              turn, and what it took it as (0054): set together or not at all.
--   urgency                    the urgency the post was sent with, which a later send of the
--                              attempt hands the listener again (0158).
--   connected_only             'connected_only' where the request asked for a session that runs
--                              now, which every later attempt inherits (20261114081434).
--   withdrawn_at               when a stop withdrew the attempt (20261203072649).
--   command_outcome,           the terminal outcome a reply reported for a command, and when; only
--   command_outcome_at         an accepted attempt holds one (20261203222217).
--   queues_unknown_session     true on an attempt of a post that was or is sent as a message is:
--                              one a message route wrote, one carried from message_deliveries,
--                              one to the recipient of a person's comment on an issue, with no
--                              ask and no anchor, whose request gives that recipient alone in
--                              mentions, with a delivery, and each later attempt of the same
--                              mention. Dispatch queues such an
--                              attempt for a session the listener holds no record of, and its
--                              relay pins the session the attempt's session:<id> target names, as
--                              it did for every message; any other mention of an issue's or a
--                              document's comment keeps its failure and its unpinned session.
--
-- The one acceptance per comment is held by the primary key of comment_acceptances (20261230200004).
--
-- Every column but the flag is nullable with no default and every check is added `not valid`, so
-- no statement reads or rewrites a stored row: every stored row holds null in each new column,
-- which each check admits. The flag is not null with the constant default false, which Postgres
-- keeps in the catalog and writes into no stored row. The release before this one names none of
-- the columns, so it serves on this schema, and each attempt it writes holds false. The
-- statements take ACCESS EXCLUSIVE on comment_deliveries until commit, and every read and write of
-- comment_deliveries waits behind them. Half a second, shorter than deadlock_timeout, makes this
-- migration give up first with 55P03, having applied nothing, and the runner tries it again within
-- its retry budget (pgmigrate.RetryLockTimeouts). Rolling back past it is an image rollback alone.
set local lock_timeout = '500ms';

alter table comment_deliveries
  add column accepted_at timestamptz,
  add column accepted_as text,
  add column urgency text,
  add column connected_only text,
  add column withdrawn_at timestamptz,
  add column command_outcome text,
  add column command_outcome_at timestamptz,
  add column queues_unknown_session boolean not null default false;

alter table comment_deliveries add constraint comment_deliveries_accepted_as_check
  check (accepted_as in ('user_turn')) not valid;
alter table comment_deliveries add constraint comment_deliveries_accepted_check
  check ((accepted_at is null) = (accepted_as is null)) not valid;
alter table comment_deliveries add constraint comment_deliveries_urgency_check
  check (urgency in ('low', 'med', 'high', 'blocking')) not valid;
alter table comment_deliveries add constraint comment_deliveries_connected_only_check
  check (connected_only = 'connected_only') not valid;
alter table comment_deliveries add constraint comment_deliveries_command_outcome_check
  check ((command_outcome is null and command_outcome_at is null) or
         (command_outcome is not null and command_outcome in ('ran', 'refused', 'not_sent') and
          command_outcome_at is not null and accepted_at is not null)) not valid;
