alter table workflow_run_report_acceptances add column original_reply bytea;

update workflow_run_report_acceptances accepted
set original_reply = kept.response
from request_keys kept, workflow_run_reports receipt
where kept.login = accepted.key_owner
  and kept.idempotency_key = accepted.request_key
  and kept.request_digest = accepted.request_digest
  and receipt.id = accepted.receipt_id
  and kept.method = 'PUT'
  and kept.path = '/api/v2/issues/' || receipt.issue_key || '/runs/' || receipt.run_id::text || '/reports'
  and kept.status = 200
  and kept.response is not null;

alter table workflow_run_report_acceptances alter column original_reply set not null;
