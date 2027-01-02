import {
  compareTime,
  dispatchArtifactReviewOutcome,
  matching,
  object,
  type Row,
  required,
  rows,
  SourceError,
  text,
  time,
} from "./record-model";
import {
  dispatchAnswerMatchesEvent,
  dispatchAnswerRequestItem,
  dispatchAnswersRoute,
  isRecordedDispatchAnswer,
  judgeSessionId,
} from "./request-evidence";

interface AttributionIdentities {
  owner: string;
  cover: string;
  senders: { session: string; token: string; credential: string }[];
  brokerGrantLog: string | null;
  dispatchGrantBindings: string | null;
  dispatchGrantControls: string | null;
}

interface Issuance {
  releasedAt: string;
  controlEvent: string;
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
  return {
    owner: required(config.owner, "Dispatch owner"),
    cover,
    senders,
    brokerGrantLog:
      config.broker_grant_log == null
        ? null
        : required(config.broker_grant_log, "broker grant log path"),
    dispatchGrantBindings:
      config.dispatch_grant_bindings == null
        ? null
        : required(config.dispatch_grant_bindings, "Dispatch grant bindings path"),
    dispatchGrantControls:
      config.dispatch_grant_controls == null
        ? null
        : required(config.dispatch_grant_controls, "Dispatch native grant controls path"),
  };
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
    if (!isRecordedDispatchAnswer(request) || request.reply == null) continue;
    const reply = object(request.reply, "recorder reply");
    const item = dispatchAnswerRequestItem(request, reply);
    const at = text(reply.at);
    if (reply.schema !== "dispatch-answer" || !item || item !== reply.item || !at) continue;
    const standalone = request.route === dispatchAnswersRoute && reply.artifact_id !== undefined;
    const keys =
      standalone && Array.isArray(reply.event_ids)
        ? [...new Set(reply.event_ids)].map((event) => JSON.stringify(["review", item, event]))
        : [JSON.stringify(["ask", item, at])];
    for (const key of keys) {
      const hits = index.get(key) ?? [];
      hits.push(request);
      index.set(key, hits);
    }
  }
  return index;
}

function isDispatchAskAnswer(row: Row) {
  return row.type === "event" && row.source === "dispatch" && row.source_type === "ask.answered";
}

function isDispatchArtifactReview(row: Row) {
  return (
    row.type === "dispatch_artifact_review" &&
    row.source === "dispatch" &&
    dispatchArtifactReviewOutcome(row.source_type) !== undefined
  );
}

function matchesNativeControl(
  row: Row | null | undefined,
  owner: string,
  token: string,
  session: string,
  releaseTime: string
) {
  if (!row) return false;
  const actor = row.actor == null ? null : object(row.actor, "native control actor");
  const act = row.answer_act == null ? null : object(row.answer_act, "native control answer act");
  return (
    actor?.kind === "user" &&
    actor.proven === true &&
    matching(actor.id, owner) &&
    matching(row.answer_by, owner) &&
    act?.has_personal_token === true &&
    act.token_id === token &&
    (act.session == null || act.session === session) &&
    compareTime(time(row.answer_at, "native control answer time"), releaseTime) >= 0
  );
}

function byIssuedCredential(grantLog: Row[], bindings: Row[], controls: Row[], owner: string) {
  const nativeControls = new Map<string, Row | null>();
  for (const row of controls) {
    if (!isDispatchAskAnswer(row)) continue;
    const event = required(row.event_id, "native control event ID");
    nativeControls.set(event, nativeControls.has(event) ? null : row);
  }

  const releases = new Map<number, Row | null>();
  for (const release of grantLog) {
    const id = release.id;
    if (
      release.kind !== "grant.used" ||
      typeof id !== "number" ||
      !Number.isSafeInteger(id) ||
      id <= 0
    )
      continue;
    releases.set(id, releases.has(id) ? null : release);
  }

  const candidates: { releaseKey: string; senderKey: string; proof: Issuance }[] = [];
  const senderByRelease = new Map<string, string | null>();
  for (const binding of bindings) {
    const release =
      typeof binding.release_id === "number" ? releases.get(binding.release_id) : undefined;
    const grant = text(binding.grant_id);
    const secret = text(binding.secret);
    const credential = text(binding.credential);
    const token = text(binding.token_id);
    const controlEvent = text(binding.control_event_id);
    if (
      !release ||
      !grant ||
      release.grant_id !== grant ||
      !secret ||
      !credential ||
      !token ||
      !controlEvent ||
      !/^[1-9][0-9]*$/.test(controlEvent) ||
      release.raw == null ||
      release.session == null
    )
      continue;
    const names = object(release.raw, "broker release details").names;
    const session = judgeSessionId(object(release.session, "broker release session").session_id);
    if (!session || !Array.isArray(names) || !names.includes(secret)) continue;
    const releasedAt = time(release.at, "broker release time");
    const releaseKey = JSON.stringify([binding.release_id, secret]);
    const senderKey = JSON.stringify([session, token, credential]);
    const previous = senderByRelease.get(releaseKey);
    senderByRelease.set(
      releaseKey,
      previous === undefined || previous === senderKey ? senderKey : null
    );
    if (!matchesNativeControl(nativeControls.get(controlEvent), owner, token, session, releasedAt))
      continue;
    candidates.push({ releaseKey, senderKey, proof: { releasedAt, controlEvent } });
  }

  const index = new Map<string, Issuance[]>();
  for (const { releaseKey, senderKey, proof } of candidates) {
    if (senderByRelease.get(releaseKey) !== senderKey) continue;
    const hits = index.get(senderKey) ?? [];
    hits.push(proof);
    index.set(senderKey, hits);
  }
  return index;
}

function attribute(
  source: Row,
  config: AttributionIdentities,
  receipts: ReadonlyMap<string, Row[]>,
  issuances: ReadonlyMap<string, Issuance[]>
) {
  const event = required(source.event_id, "Dispatch event ID");
  const item = required(source.item, "Dispatch item ID");
  const at = text(source.answer_at);
  const review = isDispatchArtifactReview(source);
  const outcome = dispatchArtifactReviewOutcome(source.source_type);
  const location = {
    event_id: event,
    item,
    at,
    ...(review && { version: source.version, outcome }),
  };
  const other = { ...location, attribution: "other" as const };
  const actor = source.actor == null ? null : object(source.actor, "Dispatch event actor");
  if (
    !at ||
    actor?.kind !== "user" ||
    (review && actor.proven !== true) ||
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
  const key = review ? ["review", item, event] : ["ask", item, at];
  const matches = (receipts.get(JSON.stringify(key)) ?? []).filter((request) => {
    const reply = object(request.reply, "recorder reply");
    return (
      dispatchAnswerMatchesEvent(request.route, reply, event) &&
      (!review || (reply.version === source.version && reply.outcome === outcome))
    );
  });
  if (matches.length !== 1) return other;
  const [request] = matches;
  const session = judgeSessionId(request.judge_session);
  if (!session || (act.session != null && act.session !== session)) return other;
  const senders = config.senders.filter(
    (entry) => entry.session === session && entry.token === act.token_id
  );
  if (senders.length !== 1) return other;
  const [sender] = senders;
  if (request.credential !== sender.credential) return other;
  if (review || act.session == null) {
    if (request.idempotency_replayed !== false) return other;
    const granted = issuances.get(JSON.stringify([session, sender.token, sender.credential])) ?? [];
    if (
      !granted.some(
        (receipt) => receipt.controlEvent !== event && compareTime(receipt.releasedAt, at) <= 0
      )
    )
      return other;
  }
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
      "Usage: bun dispatch-answer-check.ts IDENTITIES.json SOURCE.jsonl REQUESTS.jsonl\n" +
        "For standalone reviews or sessionless answers, set broker_grant_log, dispatch_grant_bindings and dispatch_grant_controls in IDENTITIES.json."
    );
  const config = identities(await Bun.file(configPath).json());
  const sourceRows = await readJsonLines(sourcePath, "source evidence row");
  const sourceAnswers = sourceRows.filter(
    (row) => isDispatchAskAnswer(row) || isDispatchArtifactReview(row)
  );
  if (!sourceAnswers.length)
    throw new SourceError("No independent Dispatch answer events in the source evidence");
  const receipts = byReceipt(await readJsonLines(requestPath, "request evidence row"));
  const issuances =
    config.brokerGrantLog && config.dispatchGrantBindings && config.dispatchGrantControls
      ? byIssuedCredential(
          await readJsonLines(config.brokerGrantLog, "broker grant log row"),
          await readJsonLines(config.dispatchGrantBindings, "Dispatch grant binding row"),
          await readJsonLines(config.dispatchGrantControls, "Dispatch native grant control row"),
          config.owner
        )
      : new Map<string, Issuance[]>();
  const answers = sourceAnswers.map((source) => attribute(source, config, receipts, issuances));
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
