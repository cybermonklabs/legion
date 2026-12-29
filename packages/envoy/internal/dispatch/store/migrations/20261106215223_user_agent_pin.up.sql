-- replaces: 20261106215223_user_agent_pin.up.sql sha256:702445bb11cb222292545bf1a0bbe1a586f9828f07173444aa11ad13695e300e
-- replaces: 20261106215223_user_agent_pin.up.sql sha256:7418d7edf8a9231e9f48d14f75bed94037bc17bec2937de7fec48ee293078a45
-- replaces: 20261106215223_user_agent_pin.up.sql sha256:b3948715f69c48ddff235bfdf9ab594b769eea21b16bf225c6a692b0a00470b9
create table user_agent_pin (
  login text not null,
  session_id text not null,
  pinned_at timestamptz not null,
  primary key (login, session_id)
);
