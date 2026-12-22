/**
 * The issue a filing makes, as the Dispatch replay stand-in (replay-writes.ts `#fileIssue`)
 * answers `POST /api/v1/issues` with it and its later reads give it (model.Issue, IssueDetails;
 * api/issue_create.go), and the components (`chosenComponents`) and the dependency list
 * (`chosenDependencies`) an issue's own write chose, which a filing and an update
 * (`#updateIssue`) both set.
 */
import { isJson, type Json, text } from "./replay-values";

/** The issue a filing of `input`, the body of `POST /api/v1/issues`, makes, as a read of it gives
 *  it: `key`, the next key of `project` the case names; its `title`; its `parent` and `above`, the
 *  issue that parent names as the run holds it; filed by `actor` at `created`. */
export function filedIssue(
  input: Json,
  {
    key,
    project,
    title,
    parent,
    above,
    actor,
    created,
  }: {
    readonly key: string;
    readonly project: string;
    readonly title: string;
    readonly parent: string | null;
    readonly above: Json | undefined;
    readonly actor: Json;
    readonly created: string;
  }
): Json {
  const priority = typeof input.priority === "number" ? input.priority : null;
  const repo = text(input.repo) ?? null;
  const given = isJson(input.components) ? input.components : undefined;
  // componentsScan.resolve (issue_components.go): the nearest issue up the chain that chose a
  // mode, else inherit with none.
  const aboveComponents = isJson(above?.components) ? above.components : undefined;
  const chosenAbove =
    aboveComponents !== undefined && aboveComponents.mode !== "inherit"
      ? aboveComponents
      : undefined;
  const dependencies = chosenDependencies(input) ?? [];
  return {
    advances: (Array.isArray(input.advances) ? input.advances : []).map((advance) => ({
      id: advance,
      inherited: false,
    })),
    advances_revision: 0,
    artifacts: [],
    assignee:
      text(input.assignee) ?? (above?.project === project ? (text(above?.assignee) ?? null) : null),
    blocked_by: dependencies,
    children: [],
    claim: null,
    closed_at: null,
    comment_count: 0,
    components:
      given !== undefined
        ? chosenComponents(given)
        : chosenAbove === undefined
          ? { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] }
          : { ...chosenAbove, inherited_from: chosenAbove.inherited_from ?? parent },
    created_at: created,
    created_by: actor,
    decisions_artifact_id: "",
    design_gates: [],
    due_date: text(input.due_date) ?? null,
    external_links: [],
    holder_state: null,
    key,
    labels: Array.isArray(input.labels) ? input.labels : [],
    last_seen: null,
    last_seq: 1,
    needs: dependencies,
    number: Number(key.split("-").at(-1)),
    open_asks: [],
    parent,
    plan_artifact_id: "",
    primary_artifact_id: "",
    priority,
    priority_from:
      priority === null && above !== undefined
        ? typeof above.priority === "number"
          ? parent
          : (above.priority_from ?? null)
        : null,
    progress: { children: null, tasks: null },
    project,
    rank: `0|${key}`,
    // A new issue's delivery-rank revision: no rank input of it has changed, so it has no row of
    // delivery_rank_issue_revisions and loadIssue reads 0 (store.IssueRankRevisionOf).
    rank_revision: 0,
    referenced_by_count: 0,
    repo,
    resolved_priority:
      priority ?? (typeof above?.resolved_priority === "number" ? above.resolved_priority : null),
    resolved_repo: repo ?? text(above?.resolved_repo) ?? null,
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
    status: "triage",
    takeable_at: null,
    title,
    updated_at: created,
    verification_artifact_id: "",
  };
}

/** The components an issue's own write chose (IssueComponentsInput), as an issue read gives them. */
export function chosenComponents(input: Json): Json {
  return {
    ids: Array.isArray(input.ids) ? input.ids : [],
    inherited_from: null,
    mode: String(input.mode),
    reason: text(input.reason) ?? null,
    unknown: [],
  };
}

/** The dependency list of a decoded write (api/issue_relations.go decodeIssueWaits): needs
 *  takes precedence, null is absent, and [] clears; undefined leaves an update unchanged.
 *  jsonBody leaves type refusals, including blocked_by's diagnostics for identical dual members,
 *  to the case's parser. Both response spellings use this one list. */
export function chosenDependencies(input: Json): unknown[] | undefined {
  const list = Array.isArray(input.needs) ? input.needs : input.blocked_by;
  return Array.isArray(list) ? list : undefined;
}
