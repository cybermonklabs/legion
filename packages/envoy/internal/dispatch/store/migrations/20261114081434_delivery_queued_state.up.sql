-- 20261114081434_delivery_queued_state.up.sql
-- replaces: 20261114081434_delivery_queued_state.up.sql sha256:dc0ccd022d2dcfc25ce10382292e3aeda6dd625d277ff9ff5dea0d5f8f4cd1ca
-- INFRA-626: a fourth delivery attempt state, `queued`. The Envoy listener now takes a message for
-- a session it knows and that is not running, stores it, and answers `state: "stopped"`
-- (cmd/listener/api.go, sendHandler); the session reads it from its own consumer when it runs
-- again, within the 72 hours the stream keeps it. Dispatch records such an attempt `queued` rather
-- than `failed`, so a person's direct message, mention or broadcast to a stopped but known session
-- waits for that session instead of being thrown away.
--
-- Every statement widens what the schema allows and narrows nothing, which is what a rolling
-- update requires (`internal/dispatch/store/README.md`): the release
-- before this one writes only 'pending', 'sent' and 'failed' and never names the new column, all
-- of which this schema still takes, so the old build and the new build run against it at once.
--
-- The two state checks, 0039's on comment_deliveries and 0046's on message_deliveries, gain
-- 'queued'. Each is dropped without `cascade` and added back `not valid`, which records the check
-- for every row written from now on without reading a stored one: no stored row can fail a check
-- wider than the one it was written under, so the read a validation makes would find nothing.
--
-- message_deliveries gains `connected_only`: null, or 'connected_only' where the request that
-- stored the message asked for a session that is running now - the live view's model and thinking
-- switch alone asks it, on the agents route (api/messages.go, createAgentMessageInput.ConnectedOnly).
-- The flag is attempt 1's, which every later attempt inherits: a Retry or a mode change opens its
-- attempt with the first attempt's value (api/message_delivery.go, insertMessageDeliveryAttempt),
-- so a refused switch is refused again and nothing is stored for it. It is persisted because every
-- send of an attempt is the outbox relay's, made from the attempt's row and its delivery intent,
-- which never saw the request; neither the delivery sweep nor a repeat under the request's key
-- sends an attempt. The switch rule itself is no row's: every send of a
-- person's own Send or Aside (not one an agent wrote for them) on no issue, no broadcast's copy,
-- whose body is one /model or /effort line asks for a running session, judged from the message and
-- the mode that attempt is sent in (api/messages.go, isSessionSwitch; the relay asks the switch
-- rule in api/relay_message_intent.go, messageRelay.prepare), so a switch whose rows carry no flag
-- is still never stored for a stopped session to apply at an unknown
-- later time. Every other message, a BTW or an issue message among them, follows its stored flag:
-- a stopped session's listener queues it unless its request asked for a running session. A nullable
-- text column with no default is written into the catalogue alone and rewrites no row; null is
-- every stored row's own answer, since no earlier release sent a request that asked. Its check is
-- added `not valid` for the same reason as the state checks: no stored row holds a value.
-- comment_deliveries gains no connected_only column (only its state check gains 'queued'): a
-- comment's mention is never a switch.
--
-- replaces: 20261114081434_delivery_queued_state.up.sql sha256:beeef3679bc6d6b1f6f6b9f1f8b22c05ce38973a96acac2af18c84cdac9bb825
-- replaces: 20261114081434_delivery_queued_state.up.sql sha256:44698c468c8a69a7787aa54f6a7be2d6783363e2e0e664a53b865f71083c7b4b
-- replaces: 20261114081434_delivery_queued_state.up.sql sha256:d3d9aaf9d2f8037132f208de22db8e2785f91d704dfe91565a6798dd80a68f8b
-- Every statement changes only the catalog: drop a constraint without CASCADE, add a NOT VALID
-- check, or add a nullable text column without a default. Each ALTER takes ACCESS EXCLUSIVE on its
-- table under the runner's lock timeout and holds it until the migration's transaction commits
-- with its version record, and refuses and rewrites no row.
-- Rolling back past this migration is an image rollback alone, which leaves the widened checks
-- and the column in place. Restoring 0039's and 0046's narrower checks by hand needs nothing more
-- while no row carries 'queued'; once one does, every 'queued' row has to be rewritten by hand
-- first.
--
-- The index the session's answers read over these states is the next migration's
-- (20261114081435), built concurrently, and the one it replaces is dropped after it
-- (20261114081436).
--
-- The widened checks are `comment_deliveries_state_check` (`0039`) and
-- `message_deliveries_state_check` (`0046`). The switch rule tests one `/model <value>` or `/effort
-- <value>` line for a person's own Send or Aside, including Retry, Use Aside instead, or resume
-- where the earlier release did not store a flag. A BTW or an agent's message for its person is not
-- such a switch. Dispatch can also queue a targeted delivery itself when the listener does not know
-- the session (`queueForUnknownSession`).
alter table comment_deliveries
  drop constraint comment_deliveries_state_check,
  add constraint comment_deliveries_state_check
    check (state in ('pending', 'sent', 'queued', 'failed')) not valid;

alter table message_deliveries
  drop constraint message_deliveries_state_check,
  add constraint message_deliveries_state_check
    check (state in ('pending', 'sent', 'queued', 'failed')) not valid,
  add column connected_only text,
  add constraint message_deliveries_connected_only_check
    check (connected_only = 'connected_only') not valid;
