def issue_events($page; $type):
  [$page[] | select(.type == $type) | .payload = (.payload.payload // .payload)];

def protected_merges($work; $repo):
  $work.finalized | map(select(.repo == $repo and .base_ref == "main" and .outcome == "merged" and .protected_base and .in_delivery_set));

def delivery_finalizations($page; $delivery):
  issue_events($page; "pull_request.finalized") | map(select(.payload |
    .repo == $delivery.repo and .number == $delivery.number and .base_ref == $delivery.base_ref and
    .outcome == "merged" and .protected_base and .in_delivery_set and .merged_commit == $delivery.merged_commit));

def close_refusals($page):
  issue_events($page; "request.answered") | map(select(
    .payload.request_kind == "work_decision" and .payload.answer == "refused" and
    .payload.reason == "close_basis_unmet" and
    any(.payload.result.unmet[]; .condition == "after_merge")));

def post_merge_close_refusals($page; $merge):
  close_refusals($page) | map(select(.seq > $merge.seq and
    all(.payload.result.unmet[]; .condition != "delivery")));
