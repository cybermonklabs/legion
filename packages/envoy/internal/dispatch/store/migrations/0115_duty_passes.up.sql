-- replaces: 0115_duty_passes.up.sql sha256:753eb5f49e3fe883643ceb7db0fbdfd3fe59bdaecdaad5d8dcefceb2e1cbf24b
-- replaces: 0115_duty_passes.up.sql sha256:651f8786e9bddb661f409bf18cd98a804dd50e4943f06b5f37a28679ec7e80e0
create table duty_passes (
    lease text primary key,
    boundary timestamptz not null,
    period_ns bigint not null
);
