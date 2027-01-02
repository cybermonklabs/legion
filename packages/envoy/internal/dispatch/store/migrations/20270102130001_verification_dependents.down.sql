drop function verification_owe_on_pull_request_merges();
drop function verification_owe_dependents();
drop function verification_dependents(text[]);
drop function verification_issue_dependents(text);
drop function verification_landed_owners(text, integer, text, text, bigint, bigint);
drop function verification_pull_owners(text, integer);
