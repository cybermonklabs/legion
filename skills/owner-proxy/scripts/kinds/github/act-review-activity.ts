import { isDeepStrictEqual } from "node:util";
import type { ProxyConfig } from "../../lib/config.ts";
import { field, stringField } from "../../lib/json.ts";
import {
  type PullTarget,
  pullBinding,
  readPull,
  repositoryName,
} from "../code-owner-reviews/review-api.ts";
import { instant } from "../deployments/reads.ts";
import type { GitHubRead } from "./transport.ts";

function headRef(pull: unknown) {
  const head = field(pull, "head");
  const repository = stringField(field(head, "repo"), "full_name");
  const branch = stringField(head, "ref");
  if (repositoryName.test(repository) && branch) return { repository, ref: `refs/heads/${branch}` };
}

export async function headActivity(
  config: ProxyConfig,
  read: GitHubRead,
  target: PullTarget,
  raw: unknown,
  judged: string,
  current: string
) {
  const branch = headRef(raw);
  if (!branch) return;
  const query = new URLSearchParams({ ref: branch.ref, direction: "desc", per_page: "2" });
  const response = await read(
    config,
    target.repository,
    `/repos/${branch.repository}/activity?${query}`
  );
  if (!response.ok) return;
  const value: unknown = await response.json();
  if (!Array.isArray(value)) return;
  const [activity, prior] = value;
  const at = instant(field(activity, "timestamp"));
  const preceding = instant(field(prior, "timestamp"));
  if (
    !at ||
    (prior !== undefined && (!preceding || Date.parse(preceding) >= Date.parse(at))) ||
    field(activity, "ref") !== branch.ref ||
    field(activity, "before") !== judged ||
    field(activity, "after") !== current ||
    !["push", "force_push", "pr_merge", "merge_queue_merge"].includes(
      stringField(activity, "activity_type")
    )
  )
    return;
  const latest = await readPull(read, config, target);
  if (pullBinding(latest, target).head !== current || !isDeepStrictEqual(headRef(latest), branch))
    return;
  return { at, activity };
}
