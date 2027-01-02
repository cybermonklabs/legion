import { routes } from "./dispatch-routes";

interface WriteRoute {
  method: string;
  segments: readonly string[];
  document: "edit" | "upload" | undefined;
}

function exclusions(...groups: (readonly [fields: string, reason: string])[]) {
  return new Map(
    groups.flatMap(([fields, reason]) => fields.split(" ").map((field) => [field, reason] as const))
  );
}

const ACTOR_MEMBERS =
  "act.agent act.run act.scopes.[] act.session act.token_id act.token_name id kind origin.cwd origin.host origin.machine origin.pane origin.session_title origin.tmux owner project service";
const under = (prefix: string, members: string) =>
  members
    .split(" ")
    .map((field) => `${prefix}.${field}`)
    .join(" ");

const ATTEMPT_REFERENCES =
  "id inputs.[].attempt launches.[].binding_id legacy_task previous_attempt report.failed_tasks.[] report.handoff_id report.id report.issue report.run task team_run";
const ATTEMPT_CODE =
  "launches.[].placement.place_key launches.[].placement.repository launches.[].placement.revision prepared_placement.place_key prepared_placement.repository prepared_placement.revision report.commit report.pull_request.merge_commit report.pull_request.repository";
const ATTEMPT_TAGS =
  "decision launches.[].placement.workspace launches.[].result prepared_placement.workspace report.status report.verdict";
const RECIPIENT_MEMBERS =
  "attempts.[].delivery attempts.[].item_id attempts.[].session_id attempts.[].state attempts.[].target id kind session_id state";

function importedAttempt(attempt: string): (readonly [fields: string, reason: string])[] {
  return [
    [under(attempt, ATTEMPT_REFERENCES), "references to other records"],
    [under(attempt, ATTEMPT_CODE), "references to code, deployments or attachments"],
    [under(attempt, ATTEMPT_TAGS), "state or routing tags"],
    [under(attempt, "launches.[].agent_key model role type"), "agent, model and role selectors"],
    [under(attempt, "launches.[].session report.session"), "attribution or recipients"],
    [under(`${attempt}.report.write_recipients.items.[]`, RECIPIENT_MEMBERS), "write recipients"],
    [under(attempt, "report.received_at started_at"), "timestamps and cursors"],
  ];
}

const BODY = exclusions(
  [
    "actor agent architect_session assignee default_assignee owner session sessions.[] session_ids.[] step_session",
    "attribution or recipients",
  ],
  [under("actor", ACTOR_MEMBERS), "writer identity and origin"],
  [
    "add.[] remove.[] asked_of holders.[].claim holders.[].role holders.[].session mentions.[].target target",
    "routing or membership",
  ],
  [
    "advances.[] after artifact artifact_id ask_id blocked_by.[] check components.ids.[] folded_into id issue key needs.[] needs_add.[] needs_remove.[] parent project project.[] projects.[] responds_to team_run under",
    "references to other records",
  ],
  [
    "anchor.artifact anchor.block_range.block_id anchor.block_range.quote anchor.mark_id anchor.quote blocks.[].id in_reply_to in_reply_to_block quote rank.after rank.before reply_to reply_to_block",
    "existing text and positions used to address a passage",
  ],
  ["anchor.source_snapshot", "encoded document state at selection"],
  [
    "branch commit default_repository end_commit external external_links.[].kind external_links.[].url program repo repos.[] run_branch screenshots.[] start_commit url",
    "references to code, deployments or attachments",
  ],
  [
    "code idempotency_key options.[].id request_id selected.[] scopes.[] text_sha256 turn turn_id",
    "keys, selectors or scope codes",
  ],
  [
    "components.mode delivery kind kind.[] member_kind phase priority.[] role route state status type type.[] urgency urgency.[] visibility",
    "state or routing tags",
  ],
  ["command_outcome", "terminal-outcome enum metadata, not person-written prose"],
  [
    "design_gates.[].step gated_steps.[] gates.[].step result source steps.[]",
    "enum choices for workflow steps, results or plan source",
  ],
  [
    "cleared_before deployed_at dismiss_through ended_at expected_answer_at expected_edited_at expires_at newest_reply read_through snoozed_until started_at",
    "timestamps and cursors",
  ],
  [
    "dismissed.[] exclude_issue exclude_issues.[] pinned_items.[] read_replies.[] threads.[] unread_replies.[]",
    "filters and personal read state",
  ],
  [
    "answers.[].model design_gates.[].artifact_id experiment fix_check gates.[].artifact_id model set_model task tasks.[].id tasks.[].needs.[] tasks.[].steps.[] variant",
    "model, check, task and experiment identifiers or settings",
  ],
  [
    "deploy_repo deploy_workflow_path excluded_repos.[] population_authors.[] pr_checks_rollup_job_name pr_checks_workflow_path production_apply_step_name production_job_names.[] staging_apply_job_name staging_e2e_job_name state_url",
    "deployment configuration selectors",
  ]
);

const EDIT_OPERATIONS = exclusions([
  under("ops.[]", "after before block find into markdown op type with"),
  "operation input; judged from the edit's authoritative readback",
]);
const DOCUMENT_PRECONDITION = exclusions([
  "precondition.document precondition.blocks.[].id precondition.blocks.[].token",
  "write precondition, not the replacement",
]);
const UPLOAD_FORM = exclusions(
  ["actor", "writer identity and origin"],
  ["precondition", "write precondition, not the replacement"],
  ["upload_source", "source marker whose one accepted value is file-picker"]
);

const SCOPED_BODY = [
  {
    match: routes([
      ["POST", "/api/v1/artifacts/{id}/asks"],
      ["POST", "/api/v1/issues/{key}/asks"],
      ["POST", "/api/v2/artifacts/{id}/asks"],
      ["POST", "/api/v2/issues/{key}/asks"],
    ]),
    fields: exclusions(["comparison", "references to other records"]),
  },
  {
    match: routes([
      ["POST", "/api/v1/issues"],
      ["PATCH", "/api/v1/issues/{key}"],
      ["POST", "/api/v2/issues"],
      ["PATCH", "/api/v2/issues/{key}"],
    ]),
    fields: exclusions([
      "due_date",
      "calendar date (YYYY-MM-DD) or null, not person-written prose",
    ]),
  },
  {
    match: routes([["PATCH", "/api/v2/issues/{key}"]]),
    fields: exclusions(
      ["milestones.map_key.due_date", "calendar date (YYYY-MM-DD) or null"],
      ["milestones.map_key.expected_at", "RFC 3339 time or null"],
      [
        "milestones.map_key.issues.[] milestones.map_key.waits_for.asks.[] milestones.map_key.waits_for.issues.[] milestones.map_key.waits_for.milestones.[]",
        "references to other records",
      ],
      ["milestones.map_key.status", "state or routing tags"],
      ["milestones.map_key.tasks.[]", "task keys in the issue's selected plan"]
    ),
  },
  {
    match: routes([
      ["PUT", "/api/v1/issues/{key}/steps/{id}"],
      ["PUT", "/api/v1/issues/{key}/steps/{id}/experiment"],
      ["PUT", "/api/v1/issues/{key}/steps/{id}/rating"],
      ["PUT", "/api/v2/issues/{key}/steps/{id}"],
      ["PUT", "/api/v2/issues/{key}/steps/{id}/experiment"],
      ["PUT", "/api/v2/issues/{key}/steps/{id}/rating"],
    ]),
    fields: exclusions([
      "profile",
      "the role profile the daemon launched the run's agent with (legacy or rebuilt), not person-written prose",
    ]),
  },
  {
    match: routes([
      ["PUT", "/api/v2/issues/{key}/runs/{run}/launches/{number}"],
      ["PUT", "/api/v2/issues/{key}/runs/{run}/launches/{number}/execution"],
      ["PUT", "/api/v2/issues/{key}/runs/{run}/reports"],
    ]),
    fields: exclusions(["binding_id", "the launch binding's nonzero UUID"]),
  },
  {
    match: routes([["PUT", "/api/v2/issues/{key}/runs/{run}/launches/{number}"]]),
    fields: exclusions(
      ["agent_key role_type", "agent and role selectors"],
      ["repository revision", "references to code, deployments or attachments"],
      ["worker_key_thumbprint", "the broker-confirmed process key fingerprint"],
      ["task_text.plan_id", "the ID of the plan the task text was written from"],
      [
        "task_text.review_base task_text.review_comparison.base task_text.review_comparison.head task_text.review_comparison.merge_base task_text.review_comparison.previous task_text.review_comparison.repository",
        "references to code, deployments or attachments",
      ],
      ["task_text.review_comparison.previous_receipt", "the earlier report receipt's UUID"],
      ["task_text.review_comparison.state", "state or routing tags"]
    ),
  },
  {
    match: routes([["PUT", "/api/v2/issues/{key}/runs/{run}/launches/{number}/execution"]]),
    fields: exclusions(
      ["execution_model", "model, check, task and experiment identifiers or settings"],
      ["scope_end.at", "timestamps and cursors"],
      ["scope_end.kind", "state or routing tags (stopped or not_started)"],
      ["scope_end.session", "attribution or recipients"]
    ),
  },
  {
    match: routes([["PUT", "/api/v2/issues/{key}/runs/{run}/reports"]]),
    fields: exclusions(
      ["after_receipt", "the returned report receipt's nonzero UUID that a correction names"],
      ["failed_tasks.[]", "identifiers of failed implementation input tasks"],
      ["saved_at", "timestamps and cursors"],
      [
        "pull_request.merge_commit pull_request.repository",
        "references to code, deployments or attachments",
      ],
      ["verdict", "state or routing tags (pass or fail)"]
    ),
  },
  {
    match: routes([
      ["PUT", "/api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}"],
      ["PUT", "/api/v2/issues/{key}/attestations/{generation}/{task}/{attester}/{place}"],
      [
        "PUT",
        "/api/v2/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
      ],
    ]),
    fields: exclusions(
      [
        "step report",
        "the attesting run's step record id and its handoff id, references to other records",
      ],
      ["source_head read_head", "commit ids, references to code"],
      ["verdict", "pass, fail or read, a state tag the daemon writes, not person-written prose"]
    ),
  },
  {
    match: routes([
      ["PUT", "/api/v1/issues/{key}/plans/{id}"],
      ["PUT", "/api/v2/issues/{key}/plans/{id}"],
    ]),
    fields: exclusions(
      [
        under("archives.[]", "commit repository tag task"),
        "the archived task and the repository, tag and commit that identify its work",
      ],
      [
        "cancellations.[].task plan_attempt tasks.[].attests.[] tasks.[].child_issue tasks.[].fixes_defect transfers.[].binding transfers.[].task",
        "references to other records",
      ],
      [
        "tasks.[].agent tasks.[].model tasks.[].role tasks.[].type",
        "agent, model and role selectors",
      ],
      ["plan_group tasks.[].workspace", "state or routing tags"],
      ["tasks.[].repository", "references to code, deployments or attachments"],
      [
        "tasks.[].attesters.[].task",
        "the id of a plan task that attests another, a task identifier",
      ]
    ),
  },
  {
    match: routes([["PUT", "/api/v2/issues/{key}/workflow/import"]]),
    fields: exclusions(
      [
        "completed_without_commit.[] import_id notices.[].id notices.[].source_id person_wait.ask_id person_wait.id plan.artifact_id plan.attempts.[].attempt plan.attempts.[].task plan.attempts.[].task_key plan.id plan.issue stopped_tasks.[] waits.[].attempt waits.[].id",
        "references to other records",
      ],
      [
        "notices.[].original_session notices.[].recipient notices.[].session waits.[].session",
        "attribution or recipients",
      ],
      [
        "notices.[].kind notices.[].state plan.attempts.[].state plan.plan_group plan.source",
        "state or routing tags",
      ],
      ["notices.[].owed_at waits.[].wake_at", "timestamps and cursors"],
      [under("plan.tasks.[]", "agent model role type"), "agent, model and role selectors"],
      [
        under(
          "plan.tasks.[]",
          "attesters.[].task attests.[] child_issue dependency_inputs.[].attempt dependency_inputs.[].evidence dependency_inputs.[].issue dependency_inputs.[].task_key fixes_defect id needs.[] qualified_needs.[].issue qualified_needs.[].reference qualified_needs.[].task_key"
        ),
        "references to other records",
      ],
      [
        under(
          "plan.tasks.[]",
          "dependency_inputs.[].repository dependency_inputs.[].revision repository"
        ),
        "references to code, deployments or attachments",
      ],
      [under("plan.tasks.[]", "steps.[] workspace"), "enum choices for steps and workspaces"],
      ...importedAttempt("attempts.[]")
    ),
  },
  {
    match: routes([["PUT", "/api/v2/issues/{key}/workflow/import/continuation"]]),
    fields: exclusions(
      ["import_id plan_id", "references to other records"],
      ...importedAttempt("attempt")
    ),
  },
  {
    match: routes([
      ["PUT", "/api/v2/issues/{key}/workflow/waits/{id}"],
      ["PUT", "/api/v2/issues/{key}/workflow/waits/{id}/acknowledgement"],
    ]),
    fields: exclusions(
      [under("task_wait", "attempt binding_id task_key team_run"), "references to other records"],
      ["task_wait.session", "attribution or recipients"],
      ["deadline task_wait.wake_at", "timestamps and cursors"],
      ["disposition", "state or routing tags (received or superseded)"],
      [
        "task_wait.end_reason",
        "state or routing tags (deadline, matched, interrupted or agent_ended)",
      ]
    ),
  },
  {
    match: routes([["POST", "/api/v2/issues/{key}/tasks/{task}/take"]]),
    fields: exclusions(
      [
        "dependency_inputs.[].attempt dependency_inputs.[].evidence dependency_inputs.[].issue dependency_inputs.[].task_key held_attempt team_issue",
        "references to other records",
      ],
      [
        "capability.repository dependency_inputs.[].repository dependency_inputs.[].revision",
        "references to code, deployments or attachments",
      ],
      ["capability.role", "agent, model and role selectors"],
      [
        under("retry", "attempt findings.[] inputs.[].attempt receipt"),
        "references to other records",
      ],
      [
        under("retry.round", "failed.[] id inputs.[] members.[] released.[] reports.[]"),
        "references to other records",
      ],
      [
        under("retry.ci.[]", "check head repository"),
        "references to code, deployments or attachments",
      ],
      ["retry.ci.[].result", "state or routing tags (the recorded result of a check)"]
    ),
  },
  {
    match: routes([
      ["POST", "/api/v2/issues/{key}/tasks/{task}/release/open"],
      ["POST", "/api/v2/issues/{key}/tasks/{task}/release/close"],
    ]),
    fields: exclusions(
      [
        "attempt ended.[].attempt ended.[].binding_id hand_back.attempt hand_back.binding_id release_id",
        "references to other records",
      ],
      ["ended.[].result", "state or routing tags (checkout_mismatch)"]
    ),
  },
  {
    match: routes([["POST", "/api/v2/issues/{key}/workflow/prepared-pull-check"]]),
    fields: exclusions([
      "head inputs.* repository",
      "references to code, deployments or attachments",
    ]),
  },
  {
    match: routes([["POST", "/api/v2/issues/{key}/role-failures"]]),
    fields: exclusions(
      ["at", "timestamps and cursors"],
      ["cause kind", "state or routing tags"],
      ["detail", "the Legion daemon's own sentence about a failure; no agent writes to this route"],
      ["role", "agent, model and role selectors"],
      ["session", "attribution or recipients"],
      ["task", "references to other records"]
    ),
  },
  {
    match: routes([["POST", "/api/v2/issues/{key}/parent-approvals"]]),
    fields: exclusions([
      "carries.* divides.*",
      "references to other records (the parent block that each child block divides or carries)",
    ]),
  },
  {
    match: routes([["PUT", "/api/v2/results/{id}/supersession"]]),
    fields: exclusions(
      [
        "earlier_context.branch later_context.branch",
        "references to code, deployments or attachments",
      ],
      ["supersedes", "references to other records (the earlier result)"]
    ),
  },
  {
    match: routes([["POST", "/api/v2/issues/{key}/status-writes"]]),
    fields: exclusions([
      "write_id",
      "the marked status write's machine UUID, not person-written prose",
    ]),
  },
  {
    match: routes([
      ["POST", "/api/v1/messages/{id}/deliveries/{attempt}/accept"],
      ["PUT", "/api/v2/messages/{id}/deliveries/{attempt}/state"],
      ["PUT", "/api/v2/comments/{id}/deliveries/{attempt}/state"],
    ]),
    fields: exclusions(
      ["envoy_stored_at", "machine delivery timing (RFC3339 timestamp), not person-written prose"],
      [
        "plugin_receipt_to_accept_ms",
        "machine delivery timing (finite elapsed number in ms), not person-written prose",
      ]
    ),
  },
  {
    match: routes([
      ["PATCH", "/api/v1/priorities/{id}"],
      ["PATCH", "/api/v2/priorities/{id}"],
    ]),
    fields: exclusions([
      "expected.description expected.description.[] expected.title expected.title.[]",
      "write precondition, not the replacement",
    ]),
  },
  {
    match: routes([["POST", "/api/v2/deploys"]]),
    fields: exclusions(
      [
        "config_fingerprint image_digest",
        "the deployed build's image and configuration identifiers",
      ],
      [
        "apply_receipt.adopts apply_receipt.archive_digest apply_receipt.origin_repository_id apply_receipt.record_key apply_receipt.run_attempt apply_receipt.run_id",
        "the Apply receipt's workflow run identifiers, record key, archive digest and adopted deploy id, not person-written prose",
      ]
    ),
  },
  {
    match: routes([["PATCH", "/api/v2/me/marks"]]),
    fields: exclusions(
      [
        "filter.artifact filter.issue filter.kind.[] filter.priority.[] filter.project.[] filter.urgency.[] set.dismissed_through set.read_through",
        "inbox filters and personal read state",
      ],
      [under("items.[].actor", ACTOR_MEMBERS), "writer identity and origin"],
      [
        under(
          "items.[]",
          "cleared_before id kind newest_reply pinned_items.[] read_replies.[] read_through snoozed_until unread_replies.[]"
        ),
        "personal read state",
      ]
    ),
  },
  {
    match: routes([
      ["POST", "/api/v1/issues/{key}/results"],
      ["POST", "/api/v1/issues/{key}/results/dry-run"],
      ["POST", "/api/v1/projects/{key}/results"],
      ["POST", "/api/v2/issues/{key}/results"],
      ["POST", "/api/v2/issues/{key}/results/dry-run"],
      ["POST", "/api/v2/projects/{key}/spec-check-results"],
    ]),
    fields: exclusions(
      ["verdict", "state or routing tags"],
      ["request_id", "keys, selectors or scope codes"]
    ),
  },
  {
    match: routes([["POST", "/api/v1/issues/{key}/artifacts/{slug}/premortem-convert"]]),
    fields: exclusions(["prevented_by.[].checks.[]", "references to other records"]),
  },
  {
    match: routes([["POST", "/api/v2/issues/{key}/lenses"]]),
    fields: exclusions(["on triggered_by", "references to other records"]),
  },
  {
    match: routes([
      ["POST", "/api/v1/issues/{key}/nodes/{id}/pointers"],
      ["POST", "/api/v2/issues/{key}/nodes/{id}/pointers"],
    ]),
    fields: exclusions(
      ["from to", "references to other records"],
      ["action", "state or routing tags"]
    ),
  },
  {
    match: routes([
      ["POST", "/api/v1/issues/{key}/risks"],
      ["POST", "/api/v2/issues/{key}/risks"],
    ]),
    fields: exclusions(["lens prevented_by", "references to other records"]),
  },
  {
    match: routes([
      ["POST", "/api/v1/markdown/round-trip"],
      ["POST", "/api/v2/markdown-round-trips"],
    ]),
    fields: exclusions(
      ["markdown", "read-only markdown preview"],
      ["file", "read-only markdown file preview"]
    ),
  },
  {
    match: routes([
      ["POST", "/api/v1/markdown/file-round-trip"],
      ["POST", "/api/v2/markdown-file-round-trips"],
    ]),
    fields: exclusions(["file", "read-only markdown file preview"]),
  },
  {
    match: routes([
      ["POST", "/api/v1/projects/{key}/related"],
      ["POST", "/api/v2/projects/{key}/related-searches"],
    ]),
    fields: exclusions(["text title", "read-only related issue search"]),
  },
  {
    match: routes([
      ["POST", "/api/v1/issues/{key}/results/dry-run"],
      ["POST", "/api/v2/issues/{key}/results/dry-run"],
    ]),
    fields: exclusions([
      "negative_control observed run surface",
      "result dry run; nothing is recorded",
    ]),
  },
  {
    match: routes([
      ["POST", "/api/v1/issues/{key}/result-carries"],
      ["POST", "/api/v2/issues/{key}/result-carries"],
    ]),
    fields: exclusions(["carried_from", "references to code, deployments or attachments"]),
  },
  {
    match: routes([
      ["POST", "/api/v1/issues/{key}/result-carries/dry-run"],
      ["POST", "/api/v2/issues/{key}/result-carries/dry-run"],
    ]),
    fields: exclusions(
      ["carried_from", "references to code, deployments or attachments"],
      ["reason", "result dry run; nothing is recorded"]
    ),
  },
  {
    match: routes([
      ["POST", "/api/v1/projects/{key}/delivery-rank"],
      ["POST", "/api/v2/projects/{key}/delivery-rank"],
    ]),
    fields: exclusions([
      "holding.[] returned.[] starting.[] waiting.[]",
      "issue keys of a read-only rank request",
    ]),
  },
  {
    match: routes([
      ["POST", "/api/v1/delivery-rank"],
      ["POST", "/api/v2/delivery-rank"],
    ]),
    fields: exclusions(["issues.[]", "issue keys of a read-only rank request"]),
  },
  {
    match: routes([
      ["PUT", "/api/v1/settings/new-issue"],
      ["PUT", "/api/v2/settings/new-issue"],
    ]),
    fields: exclusions([
      "label",
      "the label the search bar's new issues carry, a deployment configuration selector",
    ]),
  },
  {
    match: routes([
      ["POST", "/api/v1/settings/new-issue/_test"],
      ["POST", "/api/v2/_test/settings/new-issue"],
    ]),
    fields: exclusions(["label", "test-only control input"]),
  },
  {
    match: routes([
      ["POST", "/api/v1/artifacts/{id}/_test/hold-persistence"],
      ["POST", "/api/v2/_test/artifacts/{id}/hold-persistence"],
    ]),
    fields: exclusions(["duration", "test-only control input"]),
  },
  {
    match: routes([
      ["POST", "/api/v1/artifacts/{id}/_test/block-cut"],
      ["POST", "/api/v2/_test/artifacts/{id}/block-cut"],
    ]),
    fields: exclusions(["block_id excerpt text", "test-only control input"]),
  },
  {
    match: routes([
      ["POST", "/api/v1/artifacts/{id}/_test/stored-version"],
      ["POST", "/api/v2/_test/artifacts/{id}/stored-version"],
    ]),
    fields: exclusions(["markdown task_progress yjs_update_v1_b64", "test-only control input"]),
  },
  {
    match: routes([
      ["POST", "/api/v1/writes/_test/slow"],
      ["POST", "/api/v2/_test/writes/slow"],
    ]),
    fields: exclusions(["method path", "test-only control input"]),
  },
  {
    match: routes([
      ["POST", "/api/v1/writes/_test/conflicts"],
      ["POST", "/api/v2/_test/writes/conflicts"],
    ]),
    fields: exclusions(["method path place sqlstate statement", "test-only control input"]),
  },
  {
    match: routes([
      ["POST", "/api/v1/artifacts/_test/recovery-holds"],
      ["POST", "/api/v2/_test/artifacts/recovery-holds"],
    ]),
    fields: exclusions(["artifact_id", "test-only control input"]),
  },
  {
    match: routes([
      ["POST", "/api/v1/github/_test/age"],
      ["POST", "/api/v2/_test/github/age"],
    ]),
    fields: exclusions(["github_user_id person repository", "test-only control input"]),
  },
  {
    match: routes([
      ["PUT", "/api/v1/artifacts/_test/safe-delete"],
      ["PUT", "/api/v2/_test/artifacts/safe-delete"],
    ]),
    fields: exclusions([
      "fail_next_append hold_off_artifact parked_append_pause settlement_commit_pause",
      "test-only control input",
    ]),
  },
  {
    match: routes([
      ["PUT", "/api/v1/artifacts/_test/room-faults"],
      ["PUT", "/api/v2/_test/artifacts/room-faults"],
    ]),
    fields: exclusions([
      "drop_legacy.[] drop_received.[] drop_sent.[] hold.[]",
      "test-only control input",
    ]),
  },
  {
    match: routes([
      ["POST", "/api/v1/artifacts/{id}/_test/delete-mark"],
      ["POST", "/api/v2/_test/artifacts/{id}/delete-mark"],
    ]),
    fields: exclusions(["action", "test-only control input"]),
  },
  {
    match: routes([
      ["POST", "/api/v1/definitions"],
      ["POST", "/api/v2/definitions"],
    ]),
    fields: exclusions(
      [
        "document",
        "reference to the document the defined words are in (or ask_id), not person-written prose",
      ],
      [
        "words.[]",
        "the person's selection of words already in that ask or document, addressing the passage to define",
      ]
    ),
  },
  {
    match: routes([["POST", "/api/v2/projects/{key}/legion-outages"]]),
    fields: exclusions(
      ["action", "state or routing tags (join or end)"],
      ["subject", "references to other records (the obligation's subject)"]
    ),
  },
  {
    match: routes([["PATCH", "/api/v2/issues/{key}"]]),
    fields: exclusions(
      [
        "check_in.session_id",
        "attribution or recipients (the agent session that the check-in reminds)",
      ],
      [
        "check_in.thread_id",
        "references to other records (a comment of the thread the check-in takes)",
      ],
      ["check_in.state", "state or routing tags (active or paused)"]
    ),
  },
  {
    match: routes([["POST", "/api/v2/issues/{key}/check-in/reminders"]]),
    fields: exclusions(["check_in_id", "references to other records (the check-in that is due)"]),
  },
  {
    match: routes([["POST", "/api/v2/issues/{key}/check-in/reports"]]),
    fields: exclusions(
      [
        "check_in_id fields.tasks.[].task",
        "references to other records (the check-in the report answers and a task of the issue's plan)",
      ],
      ["due_at", "timestamps and cursors"]
    ),
  },
  {
    match: routes([["POST", "/api/v2/issues/{key}/node-operations"]]),
    fields: exclusions(
      [
        "ops.[].op ops.[].kind ops.[].of ops.[].state ops.[].action",
        "state or routing tags (the operation, the kind of a node or a pointer, what a supersession supersedes, a node's state and what a pointers operation does)",
      ],
      [
        "ops.[].node ops.[].under ops.[].after ops.[].serves.[] ops.[].informed_by.[] ops.[].to ops.[].from",
        "references to other records (the node, its source, the requirements a check serves, what informed a requirement and the ends of a pointer)",
      ],
      ["ops.[].revision", "write precondition, not the replacement"],
      [
        under("ops.[].fields", "procedure removes subject surface when"),
        "state or routing tags (a check's enum and true-or-false fields)",
      ]
    ),
  },
  {
    match: routes([
      ["PATCH", "/api/v1/comments/{id}"],
      ["PATCH", "/api/v2/comments/{id}"],
      ["PATCH", "/api/v2/asks/{id}"],
    ]),
    fields: exclusions(["words_revision", "write precondition, not the replacement"]),
  },
  {
    match: routes([
      ["POST", "/api/v1/artifacts/{id}/asks"],
      ["POST", "/api/v1/issues/{key}/asks"],
      ["PATCH", "/api/v1/asks/{id}"],
      ["POST", "/api/v2/artifacts/{id}/asks"],
      ["POST", "/api/v2/issues/{key}/asks"],
      ["PATCH", "/api/v2/asks/{id}"],
    ]),
    fields: exclusions(["pictures.[].ref", "references to code, deployments or attachments"]),
  },
  {
    match: routes([
      ["POST", "/api/v2/artifacts/{id}/asks"],
      ["POST", "/api/v2/issues/{key}/asks"],
      ["PATCH", "/api/v2/asks/{id}"],
    ]),
    fields: exclusions([
      "uploads.[].header uploads.[].mime uploads.[].name",
      "the image uploads a dry run (dry_run=true) plans; a dry run records nothing",
    ]),
  },
  {
    match: routes([["POST", "/api/v2/going-requests"]]),
    fields: exclusions(
      ["context.block context.path context.project", "unused context inputs on this route"],
      [
        "context.issue",
        "current-page context hint, only presence affects answer validation, not stored or displayed prose",
      ]
    ),
  },
  {
    match: routes([["PATCH", "/api/v2/agents/{session_id}"]]),
    fields: exclusions(["held_messages.reason", "state or routing tags (record_unsaved)"]),
  },
  {
    match: routes([["PUT", "/api/v2/going-requests/{id}/cancellation"]]),
    fields: exclusions(["reason", "state or routing tags (empty, stopped or superseded)"]),
  },
  {
    match: routes([["PUT", "/api/v2/going-runs/{id}/plan-review"]]),
    fields: exclusions(
      ["decision", "state or routing tags (approve or reject)"],
      ["version", "write precondition, not the replacement"]
    ),
  },
  {
    match: routes([["POST", "/api/v2/going-runs"]]),
    fields: exclusions(
      [
        "continues context.block context.issue context.path context.project",
        "references to other records (the run it follows, and the page, project, issue and block it was asked from)",
      ],
      ["level line mode", "state or routing tags"]
    ),
  },
  {
    match: routes([
      ["POST", "/api/v1/me/push-subscriptions"],
      ["POST", "/api/v2/me/push-subscriptions"],
    ]),
    fields: exclusions([
      "endpoint keys.auth keys.p256dh",
      "the Web Push endpoint and keys the browser issued, not person-written prose",
    ]),
  },
  {
    match: routes([
      ["POST", "/api/v1/messages/{id}/deliveries/{attempt}/accept"],
      ["PUT", "/api/v2/messages/{id}/deliveries/{attempt}/state"],
      ["PUT", "/api/v2/comments/{id}/deliveries/{attempt}/state"],
    ]),
    fields: exclusions([
      "first_handling",
      "the listener's record of the attempt's first handoff, a proof token",
    ]),
  },
  {
    match: routes([
      ["POST", "/api/v2/session-moves"],
      ["POST", "/api/v2/session-moves/assign"],
      ["POST", "/api/v2/session-moves/consume"],
    ]),
    fields: exclusions([
      "generation legacy_source_sandbox_uid person registration_proof sandbox_uid session_id",
      "session move identifiers, proof, timestamp and owner login",
    ]),
  },
  {
    match: routes([["PUT", "/api/v2/projects/{key}/privacy-state/acks/{store}"]]),
    fields: exclusions(["held", "state or routing tags (held or none)"]),
  },
];

const SESSION_QUERY = exclusions(["session", "caller session routing"]);
const SCOPED_QUERY = [
  {
    match: routes([
      ["POST", "/api/v1/messages/{id}/reply"],
      ["POST", "/api/v2/messages/{id}/replies"],
      ["POST", "/api/v1/comments/{id}/reply"],
      ["POST", "/api/v2/comments/{id}/replies"],
      ["POST", "/api/v1/comments/{id}/direct-replies"],
      ["POST", "/api/v2/comments/{id}/direct-replies"],
    ]),
    fields: exclusions(["follow_up", "reply routing flag"]),
  },
  {
    match: routes([["POST", "/api/v2/projects/{key}/related-searches"]]),
    fields: exclusions(["include", "read-only search selector"]),
  },
  {
    match: routes([
      ["POST", "/api/v2/artifacts/{id}/asks"],
      ["POST", "/api/v2/issues/{key}/asks"],
    ]),
    fields: exclusions(["dry_run", "the flag that compares a question and opens none"]),
  },
  {
    match: routes([
      ["POST", "/api/v1/agents/{session_id}/stream/_test/publish"],
      ["POST", "/api/v2/_test/agents/{session_id}/stream/publish"],
    ]),
    fields: exclusions(
      ["as", "test-only stream selector"],
      ["before", "test-only history cursor the hook answers"]
    ),
  },
  {
    match: routes([["PUT", "/api/v2/issues/{key}/runs/{run}/launches/{number}"]]),
    fields: exclusions(["report_write_route", "the fixed durable report route selector"]),
  },
  {
    match: routes([["POST", "/api/v2/issues/{key}/tasks/{task}/take"]]),
    fields: exclusions(["return", "the flag that takes returned work again (true)"]),
  },
  {
    match: routes([["DELETE", "/api/v2/issues/{key}/runs/{run}/launches/{number}"]]),
    fields: exclusions(
      ["cancel downgrade", "launch retirement flags (true or false)"],
      ["obsolete_receipt", "the obsolete report receipt's nonzero UUID"],
      ["result", "the launch retirement result (checkout_mismatch)"]
    ),
  },
  {
    match: routes([
      ["POST", "/api/v2/artifacts/{id}/asks"],
      ["POST", "/api/v2/issues/{key}/asks"],
      ["PATCH", "/api/v2/asks/{id}"],
    ]),
    fields: exclusions(["dry_run", "dry-run flag (true or false); a dry run records nothing"]),
  },
];
export const UPLOAD_METADATA_FIELDS = ["name", "summary"] as const;
const V2_UPLOAD_QUERY = exclusions([
  UPLOAD_METADATA_FIELDS.join(" "),
  "v2 reads only the multipart form",
]);

export function dispatchTextExclusion(
  { method, segments, document }: WriteRoute,
  surface: "body" | "multipart" | "query" | "multipart-query",
  field: string
): string | undefined {
  if (surface === "multipart") return document === "upload" ? UPLOAD_FORM.get(field) : undefined;
  if (surface === "query" || surface === "multipart-query") {
    if (segments[1] === "api" && (segments[2] === "v1" || segments[2] === "v2")) {
      const reason = SESSION_QUERY.get(field);
      if (reason !== undefined) return reason;
    }
    if (surface === "multipart-query" && document === "upload" && segments[2] === "v2") {
      const reason = V2_UPLOAD_QUERY.get(field);
      if (reason !== undefined) return reason;
    }
    for (const { match, fields } of SCOPED_QUERY) {
      const reason = fields.get(field);
      if (reason !== undefined && match(method, segments) !== undefined) return reason;
    }
    return undefined;
  }
  const reason = BODY.get(field);
  if (reason !== undefined) return reason;
  if (document !== undefined) {
    const precondition = DOCUMENT_PRECONDITION.get(field);
    if (precondition !== undefined) return precondition;
    if (document === "edit") {
      const operation = EDIT_OPERATIONS.get(field);
      if (operation !== undefined) return operation;
    }
  }
  const mapValue = field.replace(/\.[^.]+$/, ".*");
  for (const { match, fields } of SCOPED_BODY) {
    const reason = fields.get(field) ?? fields.get(mapValue);
    if (reason !== undefined && match(method, segments) !== undefined) return reason;
  }
}
