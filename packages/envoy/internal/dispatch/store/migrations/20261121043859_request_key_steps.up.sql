-- replaces: 20261121043859_request_key_steps.up.sql sha256:beebf38bfd996e63633edb8d3f94b87b06ef8dafb6819af8265e534fcd23d116
-- replaces: 20261121043859_request_key_steps.up.sql sha256:e7b60a5712caf50541651547f5a37eedc87820212163ba8e22b70046f6d112d3
-- replaces: 20261121043859_request_key_steps.up.sql sha256:ae21e344daa889f1f46abb82ae99a237c2f1e902d4ab46b6cfa4d20d9af3cc35
create table request_key_steps (
    id bigint generated always as identity,
    login text not null,
    idempotency_key text not null,
    entry jsonb not null,
    moved jsonb,
    primary key (login, idempotency_key, id),
    foreign key (login, idempotency_key) references request_keys (login, idempotency_key) on delete cascade
);
