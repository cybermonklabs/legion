-- replaces: 20261101181502_doc_conditional_edit_queue.up.sql sha256:3bc2bfe927fff2f9a60f361d1e3c1c32ad79d07ecfb0f85d659bbedfb68731be
-- replaces: 20261101181502_doc_conditional_edit_queue.up.sql sha256:3626b841d3ca58238c3dded97fc3c8c0065fc4323ae977e5ebd4a802b2524669
create table doc_conditional_edit_queue (
  artifact_id uuid not null references artifacts(id) on delete cascade,
  process_id uuid not null,
  queued int not null check (queued > 0),
  primary key (artifact_id, process_id)
);
