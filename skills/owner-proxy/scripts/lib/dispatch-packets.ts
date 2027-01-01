import { mkdir, mkdtemp, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { dispatchItemRoot } from "./dispatch-item-evidence.ts";
import { JUDGE_ACTIONS, type JudgeArgumentChoices } from "./judge-actions.ts";
import type { DispatchItem, JudgeFacts } from "./judge-packet.ts";
import { requestBinding } from "./request-binding.ts";
import { timestampMicros } from "./timestamp.ts";

interface WithheldEntry {
  source: string;
  id: string;
  field: string;
  text: string;
}

const MAX_ARGUMENT_UNITS = 64_000;
const MAX_ARGUMENT_COMMENTS = 32;

function object(value: unknown): Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : {};
}

function collectArgument(
  item: DispatchItem,
  ask: Record<string, unknown>,
  comments: readonly unknown[]
) {
  const entries: WithheldEntry[] = [];
  const optionLabels: string[] = [];
  if (typeof ask.question === "string" && ask.question) {
    entries.push({ source: item.item, id: item.id, field: "question", text: ask.question });
  }
  if (item.kind === "questions" && Array.isArray(ask.options)) {
    for (const [index, value] of ask.options.entries()) {
      const option = object(value);
      if (typeof option.label === "string") optionLabels.push(option.label);
      const text = [option.label, option.description]
        .filter((value) => typeof value === "string" && value)
        .join(": ");
      if (!text) continue;
      entries.push({
        source: item.item,
        id: typeof option.id === "string" ? option.id : `${item.id}:option:${index}`,
        field: "option",
        text,
      });
    }
  }
  const requestCount = entries.length;
  const author = object(ask.author);
  const opened = timestampMicros(item.arrived);
  if (opened === undefined) return { entries, optionLabels, requestCount };
  for (const value of comments) {
    const comment = object(value);
    const by = object(comment.author);
    const at = comment.created_at ?? comment.at;
    const posted = typeof at === "string" ? timestampMicros(at) : undefined;
    if (
      typeof comment.id !== "string" ||
      typeof comment.body !== "string" ||
      posted === undefined ||
      posted <= opened ||
      comment.ask_id !== item.id ||
      typeof author.id !== "string" ||
      author.id !== by.id ||
      author.kind !== by.kind
    )
      continue;
    entries.push({
      source: `${dispatchItemRoot(item).link}/comment/${comment.id}`,
      id: comment.id,
      field: "comment.body",
      text: comment.body,
    });
  }
  return { entries, optionLabels, requestCount };
}

export async function writeDispatchPackets(
  root: string,
  item: DispatchItem,
  facts: JudgeFacts,
  ask: Record<string, unknown>,
  comments: readonly unknown[]
): Promise<string> {
  await mkdir(root, { recursive: true, mode: 0o700 });
  const dir = await mkdtemp(join(root, "owner-proxy-"));
  const { entries, optionLabels, requestCount } = collectArgument(item, ask, comments);
  const withheld = entries.map(({ source, id, field }) => ({ source, id, field }));
  const wording = entries
    .slice(0, requestCount)
    .map(({ text }) => text)
    .join("\n\n");
  const later = entries.slice(requestCount, requestCount + MAX_ARGUMENT_COMMENTS);
  const argument = later.length
    ? wording +
      `${wording ? "\n\n" : ""}${later.map(({ text }) => text).join("\n\n")}`.slice(
        0,
        Math.max(0, MAX_ARGUMENT_UNITS - wording.length)
      )
    : wording;
  const stored = [
    ...entries.slice(0, requestCount),
    ...later.map((entry) => ({ ...entry, text: entry.text.slice(0, MAX_ARGUMENT_UNITS) })),
  ];
  const choices = {
    option_labels: optionLabels,
    ...(item.kind === "questions" && { multiple: ask.multiple === true }),
    allowedActions: JUDGE_ACTIONS[item.kind],
  } satisfies JudgeArgumentChoices;
  const packet = {
    binding: requestBinding(item),
    ...choices,
    argument,
    entries: stored,
    omitted: entries.length - stored.length,
  };
  await writeFile(join(dir, "argument.json"), JSON.stringify(packet), { mode: 0o600, flag: "wx" });
  await writeFile(join(dir, "facts.json"), JSON.stringify({ item, facts, withheld }), {
    mode: 0o600,
    flag: "wx",
  });
  return dir;
}
