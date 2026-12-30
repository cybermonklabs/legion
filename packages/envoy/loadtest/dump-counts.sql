-- The behaviour before the change: no dump is refused.
begin transaction isolation level repeatable read read only;
select '{"holds": true, "refusals": [], "author_only": {"asks": 0, "nodes": {}, "comments": 0, "issues_and_documents": 0}, "private_logins": {"places": {}, "not_public": 0, "columns_read": 0, "absent": []}, "private_projects": 0, "version_pass": {"state": "", "owed": null, "packed": 0}, "unreadable_versions": {"read": 0, "unreadable": 0}}' as line;
commit;
