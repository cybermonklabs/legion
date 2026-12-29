drop trigger pull_request_heads_credit_origin_follow on pull_request_heads;
drop function pull_request_heads_credit_origin_follow();
alter table pull_request_heads drop column credit_origin;

drop trigger delivery_pull_requests_whole_identity_follow on delivery_pull_requests;
drop function delivery_pull_requests_whole_identity_follow();
drop trigger delivery_pull_requests_whole_keys_follow on delivery_pull_requests;
drop function delivery_pull_requests_whole_keys_follow();
alter table delivery_pull_requests
    drop column attribution_keys_head,
    drop column attribution_keys_base,
    drop column attribution_keys_version,
    drop column attribution_keys_repository_id,
    drop column attribution_keys_pull_request_id,
    drop column attribution_keys_held_repository_id;
