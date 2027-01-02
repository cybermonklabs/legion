import { writeFileSync } from "node:fs";
import { isDeepStrictEqual, parseArgs } from "node:util";
import { readEventPage } from "./dispatch-source.ts";
import { DispatchRecorder } from "./record-dispatch.ts";
import {
  compareTime,
  id,
  matching,
  object,
  parseReadConfig,
  ReadClient,
  type Row,
  required,
  SourceError,
  text,
  time,
} from "./record-model.ts";
import {
  dispatchAnswerMatchesEvent,
  dispatchAnswerRequestItem,
  isRecordedDispatchAnswer,
  judgeSessionId,
} from "./request-evidence.ts";

interface NativeAnswer {
  at: string;
  user: string;
  text: string | null;
  selected: string[];
  act: Row | null;
}

function expectedEvent(value: unknown, label: string) {
  const row = object(value, `${label} expectation`);
  return {
    event_id: id(row.event_id, `${label} event id`),
    request_id: row.request_id == null ? null : required(row.request_id, `${label} request id`),
  };
}

function answerFields(value: unknown, label: string): NativeAnswer {
  const row = object(value, label);
  if (row.text !== null && typeof row.text !== "string") {
    throw new SourceError(`${label} did not carry answer text or null`);
  }
  if (!Array.isArray(row.selected) || !row.selected.every((choice) => typeof choice === "string")) {
    throw new SourceError(`${label} did not carry selected choices`);
  }
  return {
    at: time(row.at, `${label} time`),
    user: required(row.user, `${label} user`),
    text: row.text,
    selected: row.selected,
    act: row.act == null ? null : object(row.act, `${label} act`),
  };
}

function answerEvent(row: Row | undefined, issue: string, item: string, label: string) {
  if (row === undefined) throw new SourceError(`Scoped Dispatch ${label} event was missing`);
  if (row.type !== "ask.answered" || row.issue_key !== issue) {
    throw new SourceError(`Scoped Dispatch ${label} event was not an answer on the expected issue`);
  }
  const payload = object(row.payload, `${label} event payload`);
  if (payload.id !== item || payload.restored === true) {
    throw new SourceError(`Scoped Dispatch ${label} event was not a write to the expected ask`);
  }
  const answer = answerFields(payload.answer, `${label} answer`);
  const actor = object(row.actor, `${label} event actor`);
  if (actor.kind !== "user" || !matching(actor.id, answer.user)) {
    throw new SourceError(`Scoped Dispatch ${label} event actor did not match its answer`);
  }
  const event = {
    event_id: id(row.id, `${label} event id`),
    event_at: time(row.created_at, `${label} event time`),
    seq: id(row.seq, `${label} event sequence`),
    actor: {
      kind: actor.kind,
      id: required(actor.id, `${label} event actor id`),
      owner: text(actor.owner),
      proven: actor.proven === true,
      act: actor.act == null ? null : object(actor.act, `${label} event actor act`),
    },
    answer,
  };
  if (!isDeepStrictEqual(event.actor.act, answer.act)) {
    throw new SourceError(`Scoped Dispatch ${label} event and answer disagreed on the act`);
  }
  return { event, previousAnswer: payload.previous_answer };
}

function recordedRequest(
  requests: readonly Row[],
  item: string,
  event: { event_id: number; answer: NativeAnswer },
  expected: string | null,
  requireRecorded: boolean
) {
  const { answer } = event;
  const nativeSession = text(answer.act?.session);
  const hits: { id: string; judge_session: string | null }[] = [];
  for (const request of requests) {
    if (
      !isRecordedDispatchAnswer(request) ||
      (requireRecorded && request.idempotency_replayed !== false) ||
      request.reply == null
    ) {
      continue;
    }
    const reply = object(request.reply, "recorded Dispatch reply");
    const requestItem = dispatchAnswerRequestItem(request, reply);
    if (
      reply.schema !== "dispatch-answer" ||
      !dispatchAnswerMatchesEvent(request.route, reply, String(event.event_id)) ||
      (requestItem !== item && reply.item !== item)
    ) {
      continue;
    }
    if (compareTime(time(reply.at, "recorded Dispatch reply time"), answer.at) !== 0) {
      continue;
    }
    const session = judgeSessionId(request.judge_session);
    if (
      requestItem !== item ||
      reply.item !== item ||
      (requireRecorded && session === null) ||
      (request.judge_session != null && session === null) ||
      (nativeSession !== null && nativeSession !== session)
    ) {
      throw new SourceError("Dispatch answer did not have a matching recorded request");
    }
    hits.push({ id: required(request.id, "recorded Dispatch request id"), judge_session: session });
  }
  if (hits.length > 1 || (expected !== null && hits[0]?.id !== expected)) {
    throw new SourceError("Dispatch answer did not have a unique matching recorded request");
  }
  return hits[0] ?? null;
}

export async function readDispatchAnswerReplacement(
  readConfig: unknown,
  expectation: unknown,
  requests: readonly Row[] = [],
  allowUnrecorded = false
) {
  const config = parseReadConfig(readConfig);
  const expected = object(expectation, "replacement scope");
  const issue = required(expected.issue, "issue key");
  const item = required(expected.item, "ask id");
  const original = expectedEvent(expected.original, "original");
  const replacement = expectedEvent(expected.replacement, "replacement");
  if (
    original.event_id < 1 ||
    replacement.event_id < 1 ||
    original.event_id === replacement.event_id
  ) {
    throw new SourceError("Expected two distinct positive Dispatch event IDs");
  }
  const requireRecorded = !allowUnrecorded;
  if (
    requireRecorded &&
    (!original.request_id ||
      !replacement.request_id ||
      original.request_id === replacement.request_id)
  ) {
    throw new SourceError("Expected two distinct recorder request IDs for comparison");
  }

  await new DispatchRecorder(config).checkIdentity();
  const client = new ReadClient(config, "dispatch");
  const { items: page, next: nextPage } = await readEventPage(
    (path, asOf) => client.get(path, asOf),
    { issue, ids: [original.event_id, replacement.event_id], limit: 2 }
  );
  if (nextPage !== null)
    throw new SourceError("Scoped Dispatch issue read returned another page");
  if (page.length === 0) throw new SourceError("Scoped Dispatch issue read returned no events");
  const byId = new Map<number, Row>();
  for (const row of page) {
    const eventId = row.id;
    if ((eventId !== original.event_id && eventId !== replacement.event_id) || byId.has(eventId)) {
      throw new SourceError("Scoped Dispatch issue read returned an unexpected or duplicate event");
    }
    byId.set(eventId, row);
  }
  const prior = answerEvent(byId.get(original.event_id), issue, item, "original").event;
  const next = answerEvent(byId.get(replacement.event_id), issue, item, "replacement");
  if (next.previousAnswer == null) {
    throw new SourceError("Scoped Dispatch replacement event did not carry a previous answer");
  }
  const previous = answerFields(next.previousAnswer, "previous answer");
  if (
    prior.seq >= next.event.seq ||
    compareTime(prior.answer.at, next.event.answer.at) >= 0 ||
    !matching(next.event.answer.user, prior.answer.user) ||
    compareTime(previous.at, prior.answer.at) !== 0 ||
    !isDeepStrictEqual({ ...previous, at: prior.answer.at }, prior.answer)
  ) {
    throw new SourceError("Scoped Dispatch replacement did not match the original answer");
  }

  const priorRequest = recordedRequest(requests, item, prior, original.request_id, requireRecorded);
  const nextRequest = recordedRequest(
    requests,
    item,
    next.event,
    replacement.request_id,
    requireRecorded
  );
  if (priorRequest !== null && priorRequest.id === nextRequest?.id) {
    throw new SourceError("Both Dispatch answers matched the same recorded request");
  }
  return {
    issue,
    item,
    original: { ...prior, request: priorRequest },
    replacement: { ...next.event, request: nextRequest },
  };
}

const usage =
  "Usage: bun dispatch-answer-replacements.ts [--allow-unrecorded] CONFIG.json EXPECTED.json OUT.json [REQUESTS.jsonl]\n" +
  "Comparison requires two distinct request IDs in EXPECTED.json and their recorded sender sessions.\n" +
  "Use --allow-unrecorded to inspect source answers when one has no recorded request.";

async function main(args: string[], log: (message: string) => void) {
  if (args.length === 1 && args[0] === "--help") {
    log(usage);
    return;
  }
  const { values, positionals } = parseArgs({
    args,
    allowPositionals: true,
    options: { "allow-unrecorded": { type: "boolean" } },
  });
  const [configPath, expectedPath, outputPath, requestPath] = positionals;
  if (
    !configPath ||
    !expectedPath ||
    !outputPath ||
    positionals.length > 4 ||
    (!values["allow-unrecorded"] && !requestPath)
  )
    throw new SourceError(usage);
  const config = object(await Bun.file(configPath).json(), "recorder configuration");
  const expectation: unknown = await Bun.file(expectedPath).json();
  const requests = requestPath
    ? (await Bun.file(requestPath).text())
        .split("\n")
        .filter((line) => line.trim() !== "")
        .map((line) => object(JSON.parse(line), "recorded Dispatch request"))
    : [];
  const result = await readDispatchAnswerReplacement(
    config.dispatch,
    expectation,
    requests,
    values["allow-unrecorded"]
  );
  writeFileSync(outputPath, `${JSON.stringify(result)}\n`, { flag: "wx", mode: 0o600 });
}

export async function runReplacementCommand(
  args: string[],
  output: Pick<typeof console, "log" | "error"> = console
): Promise<number> {
  try {
    await main(args, (message) => output.log(message));
    return 0;
  } catch (error) {
    output.error(
      error instanceof SourceError ? error.message : "Dispatch replacement capture failed"
    );
    return 2;
  }
}

if (import.meta.main) {
  const code = await runReplacementCommand(process.argv.slice(2));
  if (code !== 0) process.exitCode = code;
}
