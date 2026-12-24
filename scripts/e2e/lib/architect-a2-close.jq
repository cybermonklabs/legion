def issue_events($page; $type):
  [$page[] | select(.type == $type) | .payload = (.payload.payload // .payload)];

def close_refusals($page):
  issue_events($page; "request.answered") | map(select(
    .payload.request_kind == "work_decision" and .payload.answer == "refused" and
    .payload.reason == "close_basis_unmet" and
    any(.payload.result.unmet[]; .condition == "after_merge")));

def post_merge_close_refusals($page; $merge):
  close_refusals($page) | map(select(.seq > $merge.seq and
    all(.payload.result.unmet[]; .condition != "delivery")));
