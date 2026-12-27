drop trigger delivery_rank_base_inputs on merge_window_repositories;
drop trigger delivery_rank_pull_inputs on pull_request_heads;
drop trigger delivery_rank_binding_inputs on workflow_task_pull_requests;
drop trigger delivery_rank_plan_inputs on workflow_task_slots;
drop trigger delivery_rank_commit_inputs on delivery_rank_order_wakes;
drop function delivery_rank_commit_inputs();
drop function delivery_rank_queue_inputs();
drop function delivery_rank_order_projects(text[]);
drop table delivery_rank_order_wakes;
