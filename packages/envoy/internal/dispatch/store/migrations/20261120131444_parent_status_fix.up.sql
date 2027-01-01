-- replaces: 20261120131444_parent_status_fix.up.sql sha256:65090cf35e00002da55263ccda48b26f628838b854dcce1b4cb063ea23e26a7a
-- replaces: 20261120131444_parent_status_fix.up.sql sha256:406798f9293429d21c3e3a6417345e1a4ad5a5ebae88ec99904272af359cc5ab
-- replaces: 20261120131444_parent_status_fix.up.sql sha256:3def7d6019ee8cdcb1cc9e1a051c1c0276450a92d948880c7935a0029d01ed41
create table parent_status_fix (
    id boolean primary key default true check (id),
    ran_at timestamptz not null default now(),
    unlinked integer not null check (unlinked >= 0),
    moved integer not null check (moved >= 0)
);
