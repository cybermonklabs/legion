-- replaces: 20261111015507_check_result_retractions.up.sql sha256:e856569450a089db7374a520d8bb6fd293a488072f334c6e0681787c275c40ac
-- replaces: 20261111015507_check_result_retractions.up.sql sha256:a8145fa2c7269bbb3b598b3dd11e1dc2b1a557665ff38c39ee7c2feeb8cbbb8f
-- replaces: 20261111015507_check_result_retractions.up.sql sha256:929bd3aad8010e90995f8241ff3bc62aac8a8901de7e12e737aa98fe10736e1b
create table check_result_retractions (
    result_id uuid primary key references check_results (id) on delete cascade,
    reason text not null check (reason <> ''),
    session text not null default '',
    actor jsonb not null,
    created_at timestamptz not null default now(),
    event_seq bigint
);
