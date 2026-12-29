-- replaces: 20261204124952_issue_sessions_fill.up.sql sha256:f89e38779cdf3f080d8d5d0d5e9339c7c5e8cf5c2a25a88cf2bd0ffae50ac75f
-- replaces: 20261204124952_issue_sessions_fill.up.sql sha256:0f84bd46d97b64fc4261592cfd8f421f1064f387bf7e315ae46077cb71a4e63a
create table issue_sessions_fill (
    singleton boolean primary key default true check (singleton),
    issue_key text,
    seq integer
);

insert into issue_sessions_fill (singleton)
select true
 where exists (select from public.events);
