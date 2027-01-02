-- replaces: 20261102001033_route_roster_reason.up.sql sha256:268a2b7f5c68673974e0563cba9ae5fd3e5ce1d8007139f1ed458b961bc40e43
-- replaces: 20261102001033_route_roster_reason.up.sql sha256:5bc3167ff85b29c6b293a4389e61309d0fe427cb46bc9a5e7b446ef754d6a448
-- replaces: 20261102001033_route_roster_reason.up.sql sha256:cd6f71bfdcc315f4dc5fdd99043b76ca90e29113b18d61a92b8a4f29ecc2efb6
alter table route_roster
    add column reason text not null default '',
    add column retry_after text not null default '',
    add column reason_sent_at timestamptz;
