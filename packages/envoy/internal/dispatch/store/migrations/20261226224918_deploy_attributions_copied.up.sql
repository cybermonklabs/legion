-- Copies the deploy attributions that stood before delivery_pull_requests had columns for them. Its
-- triggers keep every later attribution equal in both places, so after this no reader needs
-- pull_request_deploys.
update public.delivery_pull_requests pr
set deploy_id = a.deploy_id, deploy_merge_sha = a.merge_sha, deploy_attributed_at = a.attributed_at
from public.pull_request_deploys a
where a.repo = lower(pr.repo) and a.number = pr.number
    and (pr.deploy_id, pr.deploy_merge_sha, pr.deploy_attributed_at)
        is distinct from (a.deploy_id, a.merge_sha, a.attributed_at);
