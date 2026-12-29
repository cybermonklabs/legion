import { matching, object, type Row, required, rows, SourceError, text } from "./record-model";
import { dispatchAnswerRoutes, judgeSessionId } from "./request-evidence";

interface AttributionIdentities {
  owner: string;
  cover: string;
  senders: { session: string; token: string; credential: string }[];
}

function identities(value: unknown): AttributionIdentities {
  const config = object(value, "attribution configuration");
  const cover = judgeSessionId(config.cover_session);
  if (!cover) throw new SourceError("Configure the manual cover's full session ID");
  const senders = rows(config.proxy_senders, "proxy senders").map((entry) => {
    const session = judgeSessionId(entry.session);
    if (!session || session === cover) throw new SourceError("Invalid proxy sender session ID");
    return {
      session,
      token: required(entry.token_id, "Dispatch token ID"),
      credential: required(entry.credential, "recorder credential label"),
    };
  });
  return { owner: required(config.owner, "Dispatch owner"), cover, senders };
}

async function readJsonLines(path: string, label: string) {
  return (await Bun.file(path).text())
    .split("\n")
    .filter((line) => line.trim())
    .map((line) => object(JSON.parse(line), label));
}

function byReceipt(requests: Row[]) {
  const index = new Map<string, Row[]>();
  for (const request of requests) {
    if (
      request.phase !== "response" ||
      request.service !== "dispatch" ||
      request.method !== "POST" ||
      typeof request.status !== "number" ||
      request.status < 200 ||
      request.status >= 300 ||
      typeof request.route !== "string" ||
      !dispatchAnswerRoutes.includes(request.route) ||
      request.reply == null
    )
      continue;
    const reply = object(request.reply, "recorder reply");
    const item = text(request.item);
    const at = text(reply.at);
    if (reply.schema !== "dispatch-answer" || !item || item !== reply.item || !at) continue;
    const key = JSON.stringify([item, at]);
    const hits = index.get(key) ?? [];
    hits.push(request);
    index.set(key, hits);
  }
  return index;
}

function attribute(source: Row, config: AttributionIdentities, index: ReadonlyMap<string, Row[]>) {
  const event = required(source.event_id, "Dispatch event ID");
  const item = required(source.item, "Dispatch ask ID");
  const at = text(source.answer_at);
  const location = { event_id: event, item, at };
  const other = { ...location, attribution: "other" as const };
  const actor = source.actor == null ? null : object(source.actor, "Dispatch event actor");
  if (
    !at ||
    actor?.kind !== "user" ||
    !matching(actor.id, config.owner) ||
    !matching(source.answer_by, config.owner)
  )
    return other;
  if (source.answer_act === null) return { ...location, attribution: "owner" as const };
  if (source.answer_act === undefined) return other;
  const act = object(source.answer_act, "recorded Dispatch answer act");
  if (act.session === config.cover && act.has_personal_token === false && act.token_id === null)
    return { ...location, attribution: "cover" as const };
  if (act.has_personal_token !== true) return other;
  const senders = config.senders.filter(
    (entry) => entry.session === act.session && entry.token === act.token_id
  );
  const matches = index.get(JSON.stringify([item, at])) ?? [];
  if (senders.length !== 1 || matches.length !== 1) return other;
  const [sender] = senders;
  const [request] = matches;
  if (request.credential !== sender.credential || request.judge_session !== sender.session)
    return other;
  return {
    ...location,
    attribution: "proxy" as const,
    request_id: required(request.id, "recorder request ID"),
  };
}

async function main() {
  const [configPath, sourcePath, requestPath] = process.argv.slice(2);
  if (!configPath || !sourcePath || !requestPath || process.argv.length !== 5)
    throw new SourceError(
      "Usage: bun dispatch-answer-check.ts IDENTITIES.json SOURCE.jsonl REQUESTS.jsonl"
    );
  const config = identities(await Bun.file(configPath).json());
  const sourceRows = await readJsonLines(sourcePath, "source evidence row");
  const sourceAnswers = sourceRows.filter(
    (row) => row.type === "event" && row.source === "dispatch" && row.source_type === "ask.answered"
  );
  if (!sourceAnswers.length)
    throw new SourceError("No independent Dispatch answer events in the source evidence");
  const receipts = byReceipt(await readJsonLines(requestPath, "request evidence row"));
  const answers = sourceAnswers.map((source) => attribute(source, config, receipts));
  console.log(JSON.stringify({ checked: answers.length, answers }));
}

try {
  await main();
} catch (error) {
  console.error(
    error instanceof SourceError ? error.message : "Could not decode Dispatch attribution evidence"
  );
  process.exitCode = 2;
}
