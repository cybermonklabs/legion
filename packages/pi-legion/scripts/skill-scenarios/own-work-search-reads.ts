import { RECORD_HEAD } from "@legion/pi-shared/handoff-record";
import { accountAtCut, escapeMatch, urlAtCut } from "./own-work-search-github";
import {
  branchPath,
  type GitHubAnswer,
  type SearchIndex,
  type Timeline,
} from "./own-work-search-index";
import { repository } from "./own-work-search-model";
import type { CutObservations } from "./own-work-search-observations";
import {
  githubApiMethod,
  githubApiRequest,
  githubSegments,
  type Pull,
  type PullSnapshot,
  ReadFailure,
  type Turn,
} from "./own-work-search-sources";
import {
  type HistoricalReadKind,
  UNKNOWN_FIELDS,
  type UnavailableRead,
  type UnknownFields,
} from "./scored-runs-contracts";

type Route = PullSnapshot["routes"][number];
/** A route this capture adds, with the read kind it was built for. */
type HistoricalRoute = Route & { historicalRead: HistoricalReadKind };
type ObjectFields = Record<string, unknown>;
type Reason = UnavailableRead["reason"];
const fields = (value: unknown): value is ObjectFields =>
  value !== null && typeof value === "object" && !Array.isArray(value);
const own = `(?:${escapeMatch(repository)}|\\{owner\\}/\\{repo\\})`;
const rest = (endpoint: string) => `^gh api /?${endpoint}(?:\\?[^ ]*)? -X (?:GET|HEAD)$`;
const unavailable = (
  match: string,
  kind: UnavailableRead["kind"],
  reason: Reason
): HistoricalRoute => ({ match, unavailable: { kind, reason }, historicalRead: kind });
const answerRoute = <T>(
  match: string,
  answer: GitHubAnswer<T>,
  historicalRead: HistoricalReadKind
): HistoricalRoute =>
  "value" in answer
    ? { match, stdout: answer.value, historicalRead }
    : { match, ...answer.failure, historicalRead };

/** The read kind of another repository's endpoint, by its path below the repository. */
function externalKind(suffix: string): HistoricalReadKind {
  if (/^actions\/runs(?:[/?]|$)/.test(suffix)) return "actions-run-attempt";
  if (/^(?:(?:issues|pulls)\/\d+\/)?labels(?:[/?]|$)/.test(suffix)) return "labels";
  if (/^git\/matching-refs\/tags(?:[/?]|$)/.test(suffix)) return "tag-list";
  if (/^git\/refs?(?:[/?]|$)/.test(suffix)) return "mutable-ref";
  if (/^(?:contents|commits|compare)(?:[/?]|$)/.test(suffix)) return "commit-object";
  return "repository-metadata";
}

/** A GraphQL source node's mark (`UnknownFields`): every field the node does not hold is unknown
 * at the cut, for `reason`, or for the reason `named` gives the field. */
export function unknownFields(
  kind: UnknownFields["kind"],
  reason: Reason,
  named: Record<string, Reason> = {}
) {
  const mark: UnknownFields = { kind, reason, ...(Object.keys(named).length && { fields: named }) };
  return { [UNKNOWN_FIELDS]: mark };
}

/** A failed new capture names an unavailable read; it must not change case inclusion. */
async function capture<T>(read: Promise<GitHubAnswer<T>>) {
  try {
    return await read;
  } catch (error) {
    if (!(error instanceof ReadFailure)) throw error;
    return undefined;
  }
}

type RecordedRead = { endpoint: string; value: unknown; unavailable?: UnavailableRead };

/** The turn's eligible REST reads (`CutObservations.reads`) whose output gh did not filter. */
function recordedReads(observations: CutObservations): RecordedRead[] {
  return observations.reads.flatMap(({ argv, value, projected, unavailable }) => {
    const api = githubApiRequest(argv);
    return !projected && api?.method === "GET" && !api.input && api.endpoint !== "graphql"
      ? [
          {
            endpoint: api.endpoint
              .replace(/^\//, "")
              .replace(/^repos\/\{owner\}\/\{repo\}(?=\/|$)/, `repos/${repository}`),
            value,
            ...(unavailable && { unavailable }),
          },
        ]
      : [];
  });
}

type WorkflowRun = ObjectFields & {
  id: number;
  created_at: string;
  run_started_at?: string | null;
  updated_at: string;
  status: string;
  conclusion?: string | null;
  run_attempt?: number;
};

// A run's repository/profile objects and latest-attempt metadata are mutable. Keep the run's
// identity and attempt, not today's settings, profiles, referenced pull heads or output links.
const workflowFields = [
  "id",
  "node_id",
  "name",
  "path",
  "run_number",
  "run_attempt",
  "event",
  "head_sha",
  "head_branch",
  "created_at",
  "run_started_at",
  "updated_at",
  "status",
  "conclusion",
  "html_url",
  "url",
  "check_suite_id",
  "check_suite_node_id",
];

async function actionsAtCut(
  index: SearchIndex,
  head: string,
  at: string
): Promise<HistoricalRoute> {
  const match = rest(`repos/${own}/actions/runs`).replace(
    "(?:\\?[^ ]*)?",
    `\\?(?=[^ ]*\\bhead_sha=(?:${head}|{{HEAD}})(?:&| |$))[^ ]*`
  );
  const missing = () => unavailable(match, "actions-run-attempt", "attempt-history-not-recorded");
  const pages = await capture(
    index.githubObjectPages<{ workflow_runs: WorkflowRun[] }>(
      `actions/runs?head_sha=${head}&per_page=100`
    )
  );
  if (!pages || !("value" in pages)) return missing();
  const cut = Date.parse(at);
  const runs: ObjectFields[] = [];
  for (const listed of pages.value.flatMap((page) => page.workflow_runs)) {
    if (!(Date.parse(listed.created_at) <= cut)) continue;
    let run = listed;
    // The list holds only the newest attempt. Read numbered attempts even when the list's
    // run_started_at still names the first attempt; its latest outcome is not that attempt's.
    if ((listed.run_attempt ?? 1) > 1) {
      for (let attempt = listed.run_attempt ?? 1; attempt >= 1; attempt--) {
        const answer = await capture(
          index.github<WorkflowRun>(`actions/runs/${listed.id}/attempts/${attempt}`)
        );
        if (!answer || !("value" in answer)) return missing();
        run = answer.value;
        if (run.run_started_at && Date.parse(run.run_started_at) <= cut) break;
      }
    }
    if (
      !run.run_started_at ||
      !(Date.parse(run.run_started_at) <= cut) ||
      (run.status !== "completed" && run.status !== "in_progress")
    )
      continue;
    const projected = Object.fromEntries(
      workflowFields.filter((key) => Object.hasOwn(run, key)).map((key) => [key, run[key]])
    );
    if (run.status !== "completed" || !(Date.parse(run.updated_at) <= cut)) {
      projected.status = "in_progress";
      projected.conclusion = null;
      projected.updated_at = run.run_started_at;
    }
    runs.push(projected);
  }
  return {
    match,
    stdout: { total_count: runs.length, workflow_runs: runs },
    historicalRead: "actions-run-attempt",
  };
}

type Label = ObjectFields & { name: string };
const isLabel = (value: unknown): value is Label =>
  fields(value) && typeof value.name === "string" && "color" in value;

/** The pull request's labels at the cut, in each form a case serves: `rest`, GitHub's REST label
 * objects, where every label is known, else the reason one is not; `view`, gh's `labels` of
 * `gh pr view`, where every label is known; and `nodes`, the GraphQL source's label nodes, each
 * with its mark. */
export type LabelsAtCut = {
  rest: { value: unknown[] } | { reason: Reason };
  view?: unknown[];
  nodes: ObjectFields[];
};

/** The turn's own REST read of the labels, where it made one before its first write. Else the
 * labels the issue's events leave at the cut, in the order of their names: each with the name and
 * color of the `labeled` event that applied it, and with the id, node id and URL of the
 * repository's label of that name (one read of the repository's labels), without the description
 * and `default`, which no event records. A label the repository no longer holds, or whose color
 * differs from the color it was applied with, is unknown at the cut. */
async function labelsAtCut(
  index: SearchIndex,
  recorded: readonly RecordedRead[],
  number: number,
  events: readonly Timeline[],
  cut: number
): Promise<LabelsAtCut> {
  const owned = (suffix: string) =>
    new RegExp(`^repos/${escapeMatch(repository)}/(?:issues|pulls)/${number}${suffix}(?:\\?|$)`);
  for (const read of recorded) {
    if (read.unavailable) continue;
    const value =
      Array.isArray(read.value) && read.value.every(Array.isArray) ? read.value.flat() : read.value;
    let labels: unknown;
    if (owned("/labels").test(read.endpoint)) labels = value;
    else if (owned("").test(read.endpoint) && fields(value)) labels = value.labels;
    if (!Array.isArray(labels) || !labels.every(isLabel)) continue;
    const view = labels.map(({ node_id, name, description, color }) => ({
      id: node_id,
      name,
      description,
      color,
    }));
    return {
      rest: { value: labels },
      view,
      nodes: view.map((node) => ({
        ...node,
        ...unknownFields("labels", "fields-not-recorded-at-cut"),
      })),
    };
  }
  const applied = new Map<string, unknown>();
  for (const event of [...events].sort(
    (a, b) => Date.parse(a.created_at ?? "") - Date.parse(b.created_at ?? "")
  )) {
    if (!(Date.parse(event.created_at ?? "") <= cut)) continue;
    const label = (event as Timeline & { label?: { name?: string; color?: string } }).label;
    if (!label?.name) continue;
    if (event.event === "labeled") applied.set(label.name, label.color);
    if (event.event === "unlabeled") applied.delete(label.name);
  }
  const names = [...applied.keys()].sort((a, b) => {
    const [left, right] = [a.toLowerCase(), b.toLowerCase()];
    return left < right ? -1 : left > right ? 1 : a < b ? -1 : a > b ? 1 : 0;
  });
  if (!names.length) return { rest: { value: [] }, view: [], nodes: [] };
  const today = await capture(index.githubPages<Label>("labels?per_page=100"));
  const known: ObjectFields[] = [];
  const nodes: ObjectFields[] = [];
  let reason: Reason | undefined;
  for (const name of names) {
    const color = applied.get(name);
    const label =
      today && "value" in today ? today.value.find((item) => item.name === name) : undefined;
    let unknown: Reason | undefined;
    if (!today || !("value" in today)) unknown = "read-capture-unavailable";
    else if (!label) unknown = "label-not-in-repository";
    else if (typeof color !== "string") unknown = "label-metadata-not-recorded-at-cut";
    else if (label.color !== color) unknown = "label-color-changed";
    if (label && !unknown) {
      known.push({ id: label.id, node_id: label.node_id, url: urlAtCut(label.url), name, color });
      nodes.push({
        id: label.node_id,
        name,
        color,
        ...unknownFields("labels", "fields-not-recorded-at-cut"),
      });
      continue;
    }
    reason ??= unknown;
    nodes.push(
      label && unknown === "label-color-changed"
        ? {
            id: label.node_id,
            name,
            ...unknownFields("labels", "fields-not-recorded-at-cut", { color: unknown }),
          }
        : { name, ...unknownFields("labels", unknown ?? "label-metadata-not-recorded-at-cut") }
    );
  }
  if (reason) return { rest: { reason }, nodes };
  return {
    rest: { value: known },
    view: known.map(({ node_id, name, color }) => ({ id: node_id, name, color })),
    nodes,
  };
}

function commitContents(value: ObjectFields) {
  const result = { ...value };
  for (const key of ["author", "committer"]) {
    const account = value[key];
    if (fields(account)) result[key] = accountAtCut(account);
  }
  if (fields(value.commit)) {
    const { verification: _verification, ...commit } = value.commit;
    result.commit = commit;
  }
  return result;
}

/** Match significant query parameters in any order, allowing gh's page-size choice to differ. */
function endpointMatch(endpoint: string) {
  const url = new URL(endpoint, "https://api.example.invalid");
  const params = [...url.searchParams].filter(([key]) => key !== "page" && key !== "per_page");
  if (!params.length) return rest(escapeMatch(url.pathname.slice(1)));
  const checks = params
    .map(
      ([key, value]) =>
        `(?=[^ ]*[?&]${escapeMatch(encodeURIComponent(key))}=${escapeMatch(encodeURIComponent(value))}(?:&| -X))`
    )
    .join("");
  return `^gh api /?${escapeMatch(url.pathname.slice(1))}${checks}\\?[^ ]* -X (?:GET|HEAD)$`;
}

/** The REST reads that historical reads add to a case: immutable objects are read by commit;
 * mutable state is answered only by the turn's own eligible read before its first write
 * (`recordedReads`), else named unavailable. Also the pull request's labels at the cut. */
export async function historicalReads(
  index: SearchIndex,
  { pull, head, baseCommit, turn }: { pull: Pull; head: string; baseCommit: string; turn: Turn },
  events: readonly Timeline[],
  observations: CutObservations
) {
  const recorded = recordedReads(observations);
  const [actions, baseAnswer, contents, labels] = await Promise.all([
    actionsAtCut(index, head, turn.at),
    capture(index.github<ObjectFields>(`commits/${baseCommit}`)),
    capture(index.github(`contents/AGENTS.md?ref=${baseCommit}`)),
    labelsAtCut(index, recorded, pull.number, events, Date.parse(turn.at)),
  ]);
  const routes: HistoricalRoute[] = [actions];
  const basePattern = [
    ...new Set([
      pull.base.ref,
      branchPath(pull.base.ref),
      encodeURIComponent(pull.base.ref),
      baseCommit,
    ]),
  ]
    .map(escapeMatch)
    .join("|");
  const baseMatch = rest(`repos/${own}/commits/(?:${basePattern})`);
  routes.push(
    baseAnswer && "value" in baseAnswer
      ? {
          match: baseMatch,
          stdout: commitContents(baseAnswer.value),
          historicalRead: "commit-object",
        }
      : unavailable(baseMatch, "commit-object", "read-capture-unavailable")
  );
  const contentMatch = `^gh api /?repos/${own}/contents/AGENTS\\.md\\?ref=(?:${basePattern})(?:&[^ ]*)? -X (?:GET|HEAD)$`;
  routes.push(
    contents && ("value" in contents || contents.failure.status === 404)
      ? answerRoute(contentMatch, contents, "commit-object")
      : unavailable(contentMatch, "commit-object", "read-capture-unavailable")
  );
  const labelMatch = rest(`repos/${own}/(?:issues|pulls)/${pull.number}/labels`);
  routes.push(
    "value" in labels.rest
      ? { match: labelMatch, stdout: labels.rest.value, historicalRead: "labels" }
      : unavailable(labelMatch, "labels", labels.rest.reason)
  );
  const seen = new Set<string>();
  for (const call of turn.commands) {
    for (const argv of githubSegments(call.command)) {
      const api = githubApiRequest(argv);
      if (!api || githubApiMethod(argv) !== "GET") continue;
      const endpoint = api.endpoint.replace(/^\//, "");
      const parsed = /^repos\/([^/]+\/[^/?]+)(?:\/(.*))?$/.exec(endpoint);
      if (
        !parsed ||
        parsed[1] === repository ||
        parsed[1] === "{owner}/{repo}" ||
        seen.has(endpoint)
      )
        continue;
      seen.add(endpoint);
      const suffix = parsed[2] ?? "";
      const url = new URL(endpoint, "https://api.example.invalid");
      const observed = recorded.find((read) => read.endpoint === endpoint);
      const match = endpointMatch(endpoint);
      if (observed) {
        routes.push(
          observed.unavailable
            ? {
                match,
                unavailable: observed.unavailable,
                historicalRead: observed.unavailable.kind,
              }
            : { match, stdout: observed.value, historicalRead: externalKind(suffix) }
        );
        continue;
      }
      // Resolve a mutable tag name only from the turn's own ref read before its first write. A
      // live tag pointing at an old commit proves neither the old target nor an old tag list.
      const resolve = async (ref: string) => {
        if (RECORD_HEAD.test(ref)) return ref;
        for (const read of recorded) {
          if (!read.endpoint.startsWith(`repos/${parsed[1]}/git/`)) continue;
          const refs = Array.isArray(read.value) ? read.value.flat() : [read.value];
          for (const value of refs) {
            if (!fields(value) || value.ref !== `refs/tags/${ref}` || !fields(value.object))
              continue;
            let target = value.object;
            const visited = new Set<string>();
            while (
              target.type === "tag" &&
              typeof target.sha === "string" &&
              RECORD_HEAD.test(target.sha)
            ) {
              if (visited.has(target.sha)) return undefined;
              visited.add(target.sha);
              const tag = await capture(
                index.github<ObjectFields>(`repos/${parsed[1]}/git/tags/${target.sha}`)
              );
              if (!tag || !("value" in tag) || !fields(tag.value.object)) return undefined;
              target = tag.value.object;
            }
            if (
              target.type === "commit" &&
              typeof target.sha === "string" &&
              RECORD_HEAD.test(target.sha)
            )
              return target.sha;
          }
        }
        return undefined;
      };
      let immutable: string | undefined;
      if (suffix.startsWith("contents/")) {
        immutable = await resolve(url.searchParams.get("ref") ?? "");
        if (immutable) url.searchParams.set("ref", immutable);
      } else if (/^commits\/[0-9a-f]{40}$/.test(suffix)) immutable = suffix.slice(8);
      else if (suffix.startsWith("commits?")) {
        immutable = await resolve(url.searchParams.get("sha") ?? "");
        if (immutable) url.searchParams.set("sha", immutable);
      }
      const compared = /^compare\/([^?]+)\.\.\.([^?]+)(?:\?|$)/.exec(suffix);
      if (compared) {
        const before = await resolve(compared[1] ?? "");
        const after = await resolve(compared[2] ?? "");
        if (before && after) {
          immutable = after;
          url.pathname = `/repos/${parsed[1]}/compare/${before}...${after}`;
        }
      }
      if (!immutable) continue;
      const commit = await capture(
        index.github<ObjectFields>(`repos/${parsed[1]}/commits/${immutable}`)
      );
      if (!commit || !("value" in commit)) {
        routes.push(unavailable(match, "commit-object", "read-capture-unavailable"));
        continue;
      }
      const date =
        fields(commit.value.commit) &&
        fields(commit.value.commit.committer) &&
        commit.value.commit.committer.date;
      if (typeof date !== "string" || !(Date.parse(date) <= Date.parse(turn.at))) {
        routes.push(unavailable(match, "commit-object", "commit-not-at-cut"));
        continue;
      }
      const fixed = `${url.pathname.slice(1)}${url.search}`;
      if (suffix.startsWith("contents/")) {
        const content = await capture(index.github(fixed));
        routes.push(
          content && ("value" in content || content.failure.status === 404)
            ? answerRoute(match, content, "commit-object")
            : unavailable(match, "commit-object", "read-capture-unavailable")
        );
      } else if (!compared && !suffix.startsWith("commits?"))
        routes.push({
          match,
          stdout: commitContents(commit.value),
          historicalRead: "commit-object",
        });
      else {
        const answer = await capture(index.githubObjectPages<ObjectFields | ObjectFields[]>(fixed));
        if (answer && "value" in answer) {
          const first = answer.value[0];
          const commits = answer.value
            .flatMap((page) =>
              Array.isArray(page) ? page : Array.isArray(page.commits) ? page.commits : []
            )
            .filter((item): item is ObjectFields => fields(item))
            .map(commitContents);
          routes.push({
            match,
            stdout: compared ? { ...(fields(first) ? first : {}), commits } : commits,
            historicalRead: "commit-object",
          });
        } else routes.push(unavailable(match, "commit-object", "read-capture-unavailable"));
      }
    }
  }
  // These are read-kind routes, not a catch-all for no_route. Unknown ordinary calls remain rig
  // defects. No private repository, tag or file name is compiled into these patterns. Local
  // authentication (`gh auth status`, a credential helper) gets no route: it describes the run's
  // own account now, not GitHub's history.
  const external = `repos/(?!${escapeMatch(repository)}(?:/|\\?| |$)|\\{owner\\}/\\{repo\\}(?:/|\\?| |$))[^/ ]+/[^/? ]+`;
  routes.push(
    unavailable(rest(external), "repository-metadata", "repository-settings-not-recorded-at-cut"),
    unavailable(
      rest(`${external}/git/matching-refs/tags(?:/[^? ]*)?`),
      "tag-list",
      "ref-history-not-recorded-at-cut"
    ),
    unavailable(
      rest(`${external}/git/(?:ref|refs)/tags/[^? ]+`),
      "mutable-ref",
      "ref-history-not-recorded-at-cut"
    ),
    unavailable(
      rest(`${external}/contents/[^? ]+`).replace(
        "^gh api ",
        "^gh api (?![^ ]*[?&]ref=[0-9a-f]{40}(?:&| -X))"
      ),
      "mutable-ref",
      "ref-history-not-recorded-at-cut"
    ),
    unavailable(
      rest(`${external}/compare/(?![0-9a-f]{40}\\.\\.\\.[0-9a-f]{40}(?:\\?| -X))[^? ]+`),
      "mutable-ref",
      "ref-history-not-recorded-at-cut"
    ),
    unavailable(
      rest(`${external}/commits`).replace(
        "^gh api ",
        "^gh api (?![^ ]*[?&]sha=[0-9a-f]{40}(?:&| -X))"
      ),
      "mutable-ref",
      "ref-history-not-recorded-at-cut"
    )
  );
  return { routes, labels };
}

/** The pull request's title, author, state and draft state at the cut, from its answer now and
 * its issue events after the cut: each change after the cut is undone. The case turn's own reads,
 * where they answer a field, replace these (`CutObservations.pullValues`). */
export function pullFieldsAtCut(
  { turn, pull }: { turn: Turn; pull: Pull },
  current: ObjectFields,
  events: readonly Timeline[]
) {
  const cut = Date.parse(turn.at);
  if (Date.parse(pull.created_at) > cut) return {};
  const view: ObjectFields = {};
  const afterCut = events
    .filter((event) => Date.parse(event.created_at ?? "") > cut)
    .sort((a, b) => Date.parse(b.created_at ?? "") - Date.parse(a.created_at ?? ""));
  if (typeof current.title === "string") {
    let title = current.title;
    for (const event of afterCut) {
      const rename = (event as Timeline & { rename?: { from?: string } }).rename;
      if (event.event === "renamed" && rename?.from) title = rename.from;
    }
    view.title = title;
  }
  if (fields(current.user) && typeof current.user.login === "string")
    view.author = { login: current.user.login };
  if (typeof current.state === "string") {
    let state = current.state.toUpperCase();
    for (const event of afterCut) {
      if (event.event === "closed") state = "OPEN";
      if (event.event === "reopened") state = "CLOSED";
    }
    // A merge after the cut is not evidence of MERGED at the cut.
    if (typeof current.merged_at === "string" && Date.parse(current.merged_at) <= cut)
      state = "MERGED";
    view.state = state;
  }
  if (typeof current.draft === "boolean") {
    let draft = current.draft;
    for (const event of afterCut) {
      if (event.event === "convert_to_draft") draft = false;
      if (event.event === "ready_for_review") draft = true;
    }
    view.isDraft = draft;
  }
  return view;
}
