-- replaces: 20261101030537_server_processes_schema.up.sql sha256:92fe9d1b7c7f1b04f01eecbbfacbee5eee8e291f184c4a69c5c7b0b037beb3e3
-- replaces: 20261101030537_server_processes_schema.up.sql sha256:3e46e88a911489957da10e9d3243d86f9711f6ffcce168ff364151e22ca486cb
-- replaces: 20261101030537_server_processes_schema.up.sql sha256:d2cd53a774e87bc788010146c95dc60b84ad31e297aea405cbddf6bc4cd0a580
alter table server_processes
  add column schema_version integer not null default 0,
  add column schema_creatable integer not null default 0,
  add column embedder_identity text not null default '',
  add column file_store boolean;
