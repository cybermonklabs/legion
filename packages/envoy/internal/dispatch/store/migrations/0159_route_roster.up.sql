-- replaces: 0159_route_roster.up.sql sha256:fc0bb9500c19f9c914c13c79edfe1d152c09d576cf1a228f0b5e2659a9f8066d
-- replaces: 0159_route_roster.up.sql sha256:fe220ed46c2d5627651c7498e32f39b81c976de7d9650190a5bc448f242c455f
-- replaces: 0159_route_roster.up.sql sha256:e8cd5e5d14897a6be268995ada57b49e13cd0609a8bcd507f0ad9893a82158b5
create table route_roster (
    id boolean primary key default true check (id),
    answered boolean not null,
    sessions jsonb not null,
    sent_at timestamptz not null,
    expires_at timestamptz not null
);
