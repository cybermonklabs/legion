import { asObject, field, isStrings, listField, stringField } from "./json.ts";

export interface JudgeStream {
  session: string | null;
  tools: string[];
  declared: string[] | null;
  advisor: number;
  models: string[];
  text: string;
  cost: number;
  unpriced: number;
}

export function readJudgeStream(stdout: string): JudgeStream {
  const stream: JudgeStream = {
    session: null,
    tools: [],
    declared: null,
    advisor: 0,
    models: [],
    text: "",
    cost: 0,
    unpriced: 0,
  };
  for (const line of stdout.split("\n")) {
    if (line.trim() === "") continue;
    let event: unknown;
    try {
      event = JSON.parse(line);
    } catch {
      continue;
    }
    const type = stringField(event, "type");
    if (type === "session") stream.session = stringField(event, "id") || null;
    if (type.includes("advisor")) stream.advisor += 1;
    if (type !== "message_end") continue;
    const message = field(event, "message");
    if (stringField(message, "customType") === "advisor") stream.advisor += 1;
    if (field(message, "role") !== "assistant") continue;
    const cost = field(field(field(message, "usage"), "cost"), "total");
    if (typeof cost === "number") stream.cost += cost;
    else stream.unpriced += 1;
    const model = stringField(message, "model");
    if (model !== "" && !stream.models.includes(model)) stream.models.push(model);
    const declared = field(field(field(message, "requestControls"), "tools"), "declared");
    if (isStrings(declared)) {
      stream.declared = [...new Set([...(stream.declared ?? []), ...declared])];
    }
    const texts: string[] = [];
    for (const part of listField(message, "content")) {
      if (field(part, "type") === "toolCall") stream.tools.push(stringField(part, "name"));
      if (field(part, "type") === "text") texts.push(stringField(part, "text"));
    }
    if (texts.length > 0) stream.text = texts.join("\n");
  }
  return stream;
}

export function isolationFault(stream: JudgeStream): string | null {
  if (stream.tools.length > 0) {
    return `the judge called ${[...new Set(stream.tools)].join(", ")}; a judge has no tools, so its answer is not used`;
  }
  if (stream.declared === null)
    return "the judge's stream shows no tool list, so its tools are unknown";
  if (stream.declared.length > 0) {
    return `the judge was offered ${stream.declared.join(", ")}; a judge has no tools, so its answer is not used`;
  }
  if (stream.advisor > 0) return "an advisor ran beside the judge, so its answer is not used";
  if (stream.unpriced > 0) return `${stream.unpriced} of the judge's model calls carried no price`;
  return null;
}

export function answerOf(text: string): Record<string, unknown> | null {
  const blocks = [...text.matchAll(/```json\s*\n([\s\S]*?)\n```/g)].map((m) => m[1] as string);
  for (const candidate of [...blocks.reverse(), text.trim()]) {
    try {
      const parsed = asObject(JSON.parse(candidate));
      if (parsed !== null) return parsed;
    } catch {}
  }
  return null;
}
