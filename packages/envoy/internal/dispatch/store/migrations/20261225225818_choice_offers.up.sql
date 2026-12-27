-- Keeps a registered study offer's scope and retirement across document settlements and restarts.
create table choice_offers (
    issue_key text not null references issues(key) on delete cascade,
    study_id uuid not null,
    generation bigint not null check (generation > 0),
    artifact_id uuid not null,
    block_id text not null,
    presentation_sha256 text not null,
    wording_sha256 text not null,
    registered_by jsonb not null,
    state text not null check (state in ('current', 'staged', 'retired', 'past')),
    ask_id uuid unique,
    primary key (issue_key, study_id, generation),
    unique (artifact_id, block_id)
);

create unique index choice_offers_one_current on choice_offers (issue_key, study_id) where state = 'current';
