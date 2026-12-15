-- 20261215001015_core_outage_items.up.sql — the dedicated Legion-outage carrier's durable state.
--
-- INFRA-3570: the Legion daemon opens one outage issue per project through the dedicated route
-- POST /api/v2/projects/{key}/legion-outages (route_api_v2_projects_{key}_legion-outages+post.go),
-- not through generic issue creation. Two tables hold its idempotent state so a retry, a crash or a
-- concurrent add never opens a second issue or double-adds an obligation.
--
-- core_outage_items maps a project's outage item to the one issue the route created for it. The
-- primary key (project, item) is the item the composed core raised; dispatch_issue is '' between
-- the row's insert and the issue's creation in the same transaction, and names the created issue
-- after. A partial unique index enforces one OPEN outage issue per project: a project may hold many
-- rows over time, but at most one with ended = false. closed_at dates the end.
create table core_outage_items (
    project       text        not null,
    item          bigint      not null check (item > 0),
    assignee      text        not null,
    dispatch_issue text       not null default '',
    ended         boolean     not null default false,
    opened_at     timestamptz not null default now(),
    closed_at     timestamptz,
    primary key (project, item)
);

-- One open outage per project. A closed row (ended = true) is excluded, so the next outage opens a
-- fresh item; two concurrent opens of different items race on this index and one is refused.
create unique index core_outage_one_open_per_project on core_outage_items (project) where not ended;

-- core_outage_effects records every obligation join and the end, each once, keyed by the core
-- effect id that raised it: the per-write idempotency key. A retry of the same (project, item,
-- effect) reads the existing row and makes no second comment or close. operation is 'join' or
-- 'end'; kind/subject/episode carry a join's obligation identity, empty on an end.
create table core_outage_effects (
    project   text   not null,
    item      bigint not null,
    effect    bigint not null check (effect > 0),
    operation text   not null check (operation in ('join', 'end')),
    kind      text   not null default '',
    subject   text   not null default '',
    episode   bigint not null default 0,
    last_error text  not null default '',
    applied_at timestamptz not null default now(),
    primary key (project, item, effect),
    foreign key (project, item) references core_outage_items (project, item)
);
