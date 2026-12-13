-- One row per answer of a person's merge-bot order (INFRA-7964 R11) that the land-mode bot read:
-- the ask, the answer's ask.answered event (0 where none matched the stored answer), the pull
-- request and head the question names, the option chosen, whether the bot followed it, why not,
-- and the later head the order covered. A row is updated as later reads decide; followed stays
-- true once set.
-- Rollout: add a bot-only table that older builds neither read nor write. Production stays
-- off/print until cutover approval.
create table merge_bot_person_order_journal (
    repo text not null,
    ask_id uuid not null,
    answer_event_id bigint not null,
    number bigint not null,
    ordered_head text not null,
    choice text not null,
    followed boolean not null,
    reason text not null,
    covered_head text not null,
    observed_at timestamptz not null default now(),
    primary key (ask_id, answer_event_id)
);
