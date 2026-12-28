drop trigger issue_order_on_insert on issue_resolved;
drop function issue_order_on_insert();
drop function issue_order_on_change();
drop function issue_order_refresh(text[]);
alter table issue_resolved drop column rank, drop column created_at, drop column updated_at, drop column project_key, drop column status;
