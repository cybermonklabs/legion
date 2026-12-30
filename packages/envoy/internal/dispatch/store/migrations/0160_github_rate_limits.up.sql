-- replaces: 0160_github_rate_limits.up.sql sha256:2dff40cbf1e2824bf4ad3b57d74a347c70ab084d510172020dbcee6832eb5c9c
-- replaces: 0160_github_rate_limits.up.sql sha256:57d86343f9180d142c941be8f59a02528302c565daa27352a8fb04390081a485
-- replaces: 0160_github_rate_limits.up.sql sha256:adbb53b4faa178aa16cc58ee3559f537ce58ff9b4e702264348c19e6bee2dcc6
create table github_rate_limits (
    scope text primary key,
    until timestamptz not null,
    strikes integer not null default 0,
    updated_at timestamptz not null default now()
);
