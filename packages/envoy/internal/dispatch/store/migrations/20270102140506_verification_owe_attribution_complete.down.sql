set local lock_timeout = '3s';

drop trigger verification_owe_pull_request_attribution_update on pull_request_heads;
drop function verification_owe_on_pull_request_attribution();
