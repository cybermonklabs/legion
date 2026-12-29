-- replaces: 20261125163550_asks_node.up.sql sha256:da3bf18a516c849e5f5c16870107888bdb11354b2c6909052d86abe0171a7d76
-- replaces: 20261125163550_asks_node.up.sql sha256:1a6002d20d806388a4822248050ed850c85fef207e3208d390150769d218f403
set local lock_timeout = '500ms';

alter table asks add column node_kind text, add column node_address text,
  add constraint asks_node foreign key (node_kind, node_address) references graph_nodes (kind, id) not valid;

alter table ask_followers add column node_kind text, add column node_address text,
  add constraint ask_followers_node foreign key (node_kind, node_address) references graph_nodes (kind, id) not valid;
