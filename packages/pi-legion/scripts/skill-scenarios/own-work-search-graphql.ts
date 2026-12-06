import { ghFieldBody } from "./gh-api";
import { escapeMatch } from "./own-work-search-github";
import { repository } from "./own-work-search-model";
import type { CutObservations } from "./own-work-search-observations";
import { type LabelsAtCut, unknownFields } from "./own-work-search-reads";
import {
  githubApiRequest,
  type IssueComment,
  type PullSnapshot,
  type Review,
} from "./own-work-search-sources";
import { graphqlBody } from "./own-work-search-writes";
import type { UnavailableRead } from "./scored-runs-contracts";

type Route = PullSnapshot["routes"][number];
type Reason = UnavailableRead["reason"];
const object = (value: unknown): value is Record<string, unknown> =>
  value !== null && typeof value === "object" && !Array.isArray(value);

/** The historical-reads GraphQL capture: the exact answers of the turn's eligible GraphQL queries,
 * each unavailable where a field of it is, and one native historical PR source, which the launcher
 * projects with the selected-operation parser of `gh-graphql.ts`. `view` holds the pull request's
 * fields at the cut, including those `observations` cannot answer, which this leaves out of the
 * source and names. */
export function graphqlReads(
  number: number,
  view: Record<string, unknown>,
  reviews: readonly Review[],
  comments: readonly IssueComment[],
  labels: LabelsAtCut,
  threads: Record<string, unknown> | undefined,
  observations: CutObservations
): { before: Route[]; after: Route[] } {
  const identity = { repository, pull: number };
  const match = "^gh api graphql .*\\bpullRequest\\s*\\(";
  const before: Route[] = [];
  const after: Route[] = [];
  const recorded = new Map<string, Route>();
  for (const read of observations.reads) {
    const api = githubApiRequest(read.argv);
    if (api?.endpoint !== "graphql" || api.input) continue;
    const body = ghFieldBody(api);
    if (!body || typeof body.query !== "string" || graphqlBody(body)?.kind !== "query") continue;
    // The existing check-run reconstruction, not a later tool result, owns CI state.
    if (/\bstatusCheckRollup\b/.test(body.query)) continue;
    recorded.set(JSON.stringify(body), {
      historicalRead: "graphql-recorded",
      match: `^gh api graphql -f query=${escapeMatch(body.query)}$`,
      request: { endpoint: "graphql", body },
      ...(read.unavailable ? { unavailable: read.unavailable } : { stdout: read.value }),
    });
  }
  after.push(...recorded.values());
  const unanswered = new Map<string, Reason>(observations.invalidViewFields);
  for (const field of ["mergeable", "mergeStateStatus", "state", "isDraft", "title", "author"]) {
    if (Object.hasOwn(view, field)) continue;
    const unavailable = {
      kind: "pull-request-fields" as const,
      reason: "fields-not-recorded-at-cut" as const,
      fields: [field],
    };
    after.push({ match, graphql: identity, unavailable, historicalRead: "graphql-source" });
    if (!unanswered.has(field)) unanswered.set(field, unavailable.reason);
  }
  if (!("labels" in view) && !unanswered.has("labels"))
    unanswered.set(
      "labels",
      "reason" in labels.rest ? labels.rest.reason : "label-metadata-not-recorded-at-cut"
    );
  for (const [field, reason] of unanswered)
    before.push({
      match: `^gh pr view(?=.* --json(?:=| )[^ ]*\\b${escapeMatch(field)}\\b)`,
      historicalRead: "view-fields",
      unavailable: {
        kind: field === "labels" ? "labels" : "pull-request-fields",
        reason,
        fields: [field],
      },
    });
  const [plain] = observations.invalidViewFields.values();
  if (plain)
    before.push({
      match: "^gh pr view(?!.* --json(?:=| ))",
      historicalRead: "view-fields",
      unavailable: { kind: "pull-request-fields", reason: plain },
    });
  const viewReviews = Array.isArray(view.reviews) ? view.reviews : [];
  // The turn's own view is the base, each node named unavailable for the fields its reads cannot
  // answer; otherwise label nodes come from the event/REST capture, with its marks.
  const labelNodes =
    Array.isArray(view.labels) && !observations.invalidPullFields.has("labels")
      ? view.labels.map((node) => {
          const held = object(node) ? { ...node } : {};
          const { named } =
            typeof held.id === "string"
              ? observations.nodeFields({ kind: "label", node: held.id })
              : { named: {} };
          for (const field of Object.keys(named)) delete held[field];
          return { ...held, ...unknownFields("labels", "fields-not-recorded-at-cut", named) };
        })
      : labels.nodes;
  const pullRequest: Record<string, unknown> = { ...view };
  for (const field of observations.invalidPullFields.keys()) delete pullRequest[field];
  Object.assign(pullRequest, {
    labels: { totalCount: labelNodes.length, nodes: labelNodes },
    ...(threads && { reviewThreads: threads }),
    reviews: {
      totalCount: reviews.length,
      nodes: reviews.map((row, index) => ({
        ...("node_id" in row && typeof row.node_id === "string" && { id: row.node_id }),
        ...unknownFields("pull-request-fields", "fields-not-recorded-at-cut"),
        databaseId: row.id,
        author: {
          login: row.user.login,
          ...unknownFields("pull-request-fields", "fields-not-recorded-at-cut"),
        },
        body: row.body,
        state: row.state,
        submittedAt: row.submitted_at,
        url: row.html_url,
        commit: viewReviews[index]?.commit ?? { oid: row.commit_id },
      })),
    },
    comments: {
      totalCount: comments.length,
      nodes: comments.map((row) => ({
        id: row.node_id,
        ...unknownFields("pull-request-fields", "fields-not-recorded-at-cut"),
        databaseId: row.id,
        author: row.user && {
          login: row.user.login,
          ...unknownFields("pull-request-fields", "fields-not-recorded-at-cut"),
        },
        body: row.body,
        createdAt: row.created_at,
        updatedAt: row.updated_at,
        url: row.html_url,
      })),
    },
  });
  const named = Object.fromEntries(
    [...observations.invalidPullFields].filter(([field]) => !Object.hasOwn(pullRequest, field))
  );
  after.push({
    historicalRead: "graphql-source",
    match,
    graphql: identity,
    stdout: {
      data: {
        repository: {
          pullRequest: {
            ...pullRequest,
            ...unknownFields("pull-request-fields", "fields-not-recorded-at-cut", named),
          },
        },
      },
    },
  });
  return { before, after };
}
