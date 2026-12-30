-- replaces: 20261105093505_user_agent_thread_dismissed.up.sql sha256:351069b729ca23455cc34293c59585500b4d0bcc69f4b4b339c8848e7edbd550
-- replaces: 20261105093505_user_agent_thread_dismissed.up.sql sha256:392d51731e24add0006f851afbd5c2cbd6bff58ec5f2d14496f8145c91cbbeed
-- replaces: 20261105093505_user_agent_thread_dismissed.up.sql sha256:932f95dba392c8283762e9ab9e72e60ea4cb36d5ad9baf1e42f06d08d1e6f95f
create table user_agent_thread_dismissed (
  login        text not null,
  message_id   uuid not null,
  dismissed_at timestamptz not null,
  primary key (message_id, login)
);

create index user_agent_thread_dismissed_login_dismissed_at
  on user_agent_thread_dismissed (login, dismissed_at desc, message_id desc);
