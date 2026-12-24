alter table issue_role_session_holders
    drop column request_id,
    drop column attempt,
    drop column state;

alter table handoffs
    drop column session_request_id,
    drop column attempt,
    drop column outcome,
    drop column evidence;

drop table repository_protected_bases;
drop table issue_close_basis;
drop table work_obligations;
drop table work_delivery_sets;
drop table work_actions;
drop table work_decisions;
drop table work_records;
drop table project_engine_state;
drop table issue_engine_state;
