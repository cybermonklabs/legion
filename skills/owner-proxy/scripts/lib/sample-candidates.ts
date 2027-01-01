import { isDeepStrictEqual } from "node:util";
import { askItem } from "../kinds/dispatch/shape.ts";
import type { DispatchRead } from "../kinds/dispatch/transport.ts";
import { registeredSources, sourceScopeForMode } from "../kinds/registry.ts";
import { effectiveMode, type ProxyConfig } from "./config.ts";
import { dispatchAskTarget, readAsk } from "./dispatch-ask.ts";
import type { ProxyEntry } from "./entry.ts";
import { field, stringField } from "./json.ts";
import type { SampleCandidate } from "./sample-types.ts";
import type { CompletedDraw } from "./sample-wake-verdicts.ts";

const reviewOptions = ["Approve", "Request changes"];
const deploymentOptions = ["Approve", "Reject"];

export async function prepareSampleCandidate(
  { draw, item }: CompletedDraw,
  config: ProxyConfig,
  records: readonly ProxyEntry[],
  readSource: DispatchRead
): Promise<SampleCandidate> {
  if (item.source === "dispatch") {
    const target = dispatchAskTarget(item.key);
    const kind = item.kind === "approvals" ? "approval" : "question";
    const { ask } = await readAsk(target, (path, asOf) => readSource(config, path, asOf));
    const actual = askItem(ask, kind);
    if (
      actual.item !== item.key ||
      actual.project !== item.project ||
      !isDeepStrictEqual(actual.revision, draw.revision) ||
      actual.arrived !== item.arrivedAt ||
      config.always_ask.some((key) => actual.keys?.includes(key)) ||
      ask.state !== "open" ||
      ask.answer != null ||
      ask.waiting_on !== "human" ||
      stringField(ask, "waiting_on_person").toLowerCase() !== config.owner.email.toLowerCase()
    ) {
      throw new Error(`The source revision no longer matches the sampled verdict of ${item.key}`);
    }
    if (item.kind === "approvals") {
      return {
        ...item,
        question: `How should this approval request be decided? ${item.key}`,
        options: reviewOptions,
      };
    }
    const options = ask.options ?? [];
    const question = stringField(ask, "question");
    if (
      !question.trim() ||
      !Array.isArray(options) ||
      (ask.multiple != null && typeof ask.multiple !== "boolean")
    ) {
      throw new Error("The sampled ask has unreadable wording");
    }
    const labels = options.map((row) => stringField(row, "label"));
    if (labels.some((label) => !label.trim()) || new Set(labels).size !== labels.length) {
      throw new Error("The sampled ask has unreadable options");
    }
    return { ...item, question, options: labels, multiple: ask.multiple === true };
  }
  const source = registeredSources().find(({ kind }) => kind === item.kind);
  const scope = sourceScopeForMode(config, (project) =>
    effectiveMode(config, records, item.kind, project)
  );
  const current = await source?.readWaiting(scope);
  if (
    !current?.ok ||
    !current.items.some(
      ({ item: key, project, revision, ownerWait }) =>
        !ownerWait &&
        key === item.key &&
        project === item.project &&
        isDeepStrictEqual(revision, draw.revision)
    )
  )
    throw new Error(`The GitHub revision is no longer waiting for the owner: ${item.key}`);
  if (
    item.kind === "code_owner_reviews" &&
    typeof draw.revision === "string" &&
    /^[0-9a-f]{40}$/i.test(draw.revision) &&
    /^https:\/\/github\.com\/[^/]+\/[^/]+\/pull\/\d+$/.test(item.key)
  ) {
    return {
      ...item,
      question: `What review should ${item.key} receive at commit ${draw.revision}?`,
      options: reviewOptions,
    };
  }
  const environment = stringField(draw.revision, "environment");
  const head = stringField(draw.revision, "head");
  const attempt = field(draw.revision, "run_attempt");
  const environmentId = field(draw.revision, "environment_id");
  const deployment =
    /^https:\/\/github\.com\/[^/]+\/[^/]+\/actions\/runs\/\d+#environment-(\d+)$/.exec(item.key);
  if (
    item.kind !== "deployments" ||
    !environment ||
    !/^[0-9a-f]{40}$/i.test(head) ||
    !Number.isSafeInteger(attempt) ||
    Number(attempt) < 1 ||
    !Number.isSafeInteger(environmentId) ||
    Number(environmentId) < 1 ||
    deployment?.[1] !== String(environmentId)
  ) {
    throw new Error(`No bound sample question for ${item.key}`);
  }
  return {
    ...item,
    question: `Should deployment to ${environment} proceed for ${item.key}, run attempt ${attempt} at commit ${head}?`,
    options: deploymentOptions,
  };
}
