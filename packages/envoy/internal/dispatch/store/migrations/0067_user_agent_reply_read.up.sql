-- replaces: 0067_user_agent_reply_read.up.sql sha256:ef422d754f2470898e3899dfc806cd85edeb228ac6fadd53e886c20e1d2af997
-- replaces: 0067_user_agent_reply_read.up.sql sha256:11c7d9452b1f97aa153852090b938e2b05cb42669a2b7834cddde56ef75c5aeb
-- replaces: 0067_user_agent_reply_read.up.sql sha256:7a2539d3750a105894b798f91c5856a2e495c61bcff076c83a5dd40a3ae3aa2e
create table user_agent_reply_read (
  login text not null,
  session_id text not null,
  reply_id uuid not null,
  primary key (login, reply_id)
);

create index user_agent_reply_read_session on user_agent_reply_read (login, session_id);
