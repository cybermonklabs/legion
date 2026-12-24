def issue_events($page): [$page[] | .payload = (.payload.payload // .payload)];

def protected_merges($work; $repo):
  [$work.finalized[] | select(.repo == $repo and .base_ref == "main" and .outcome == "merged" and
    .protected_base and .in_delivery_set)];

def finalization_events($page; $merge):
  [issue_events($page)[] | select(.type == "pull_request.finalized" and (.payload |
    .repo == $merge.repo and .number == $merge.number and .base_ref == $merge.base_ref and
    .outcome == "merged" and .protected_base and .in_delivery_set and .merged_commit == $merge.merged_commit))];

def basis_at($page; $revision):
  [issue_events($page)[] | select(.type == "issue.close_basis" and .seq <= $revision)] | max_by(.seq);

def pending_close_refused($page; $work; $repo; $answer):
  protected_merges($work; $repo) as $merges
  | ($merges | length) == 1 and
    (finalization_events($page; $merges[0]) as $finalized
    | ($finalized | length) == 1 and
      $answer.request_kind == "work_decision" and $answer.answer == "refused" and
      $answer.reason == "close_basis_unmet" and ($answer.current_revision | type) == "number" and
      $answer.current_revision >= $finalized[0].seq and
      (basis_at($page; $answer.current_revision) as $basis
      | $basis != null and $basis.payload.holds == false and
        any($basis.payload.unmet[]; .condition == "after_merge")));
