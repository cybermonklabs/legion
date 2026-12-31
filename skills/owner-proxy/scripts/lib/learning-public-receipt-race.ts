import { asObject } from "./json.ts";
import {
  directOwner,
  nativeEvents,
  nativeTime,
  type PublicLearningRead,
} from "./learning-public-receipt-ask.ts";
import {
  askIdPattern,
  editLabel,
  splitPublicLearningKeepOption,
  validVersion,
} from "./learning-public-receipt-format.ts";

function writerSession(value: unknown) {
  const actor = asObject(value);
  if (
    actor?.kind !== "session" ||
    actor.proven !== true ||
    typeof actor.id !== "string" ||
    !actor.id
  )
    return;
  if (actor.act == null) return actor.id;
  const act = asObject(actor.act);
  if (
    act?.session === actor.id &&
    act.session_proven === true &&
    (act.token_id == null || act.token_id === "")
  ) {
    return actor.id;
  }
}

export async function findRacedLearningWrite(
  read: PublicLearningRead,
  artifact: string,
  owner: string,
  version: number,
  writeKey: string,
  writtenAt: string
) {
  let seq = 0;
  let hasPriorApproval = false;
  for await (const event of nativeEvents(read, `/api/v1/artifacts/${artifact}`)) {
    if (event.seq !== ++seq || event.artifact_id !== artifact) return;
    const payload = asObject(event.payload);
    if (
      event.type === "artifact.approved" &&
      payload?.artifact_id === artifact &&
      validVersion(payload.version) &&
      payload.version < version &&
      payload.state === "approved" &&
      (payload.kind === undefined || payload.kind === "person") &&
      payload.carries_version == null &&
      directOwner(event.actor, owner) &&
      directOwner(payload.actor, owner)
    )
      hasPriorApproval = true;
    if (event.type !== "artifact.version") continue;
    const point = asObject(payload?.version);
    if (point?.number !== version) continue;
    const session = writerSession(event.actor);
    if (
      hasPriorApproval &&
      payload?.artifact_id === artifact &&
      point.summary === writeKey &&
      nativeTime(point.created_at) === writtenAt &&
      session &&
      Array.isArray(point.authors) &&
      point.authors.length === 1 &&
      writerSession(point.authors[0]) === session
    )
      return event.id;
    return;
  }
}

export async function* publicKeepChoices(
  read: PublicLearningRead,
  issue: string,
  writeId: number,
  versionTarget: string
) {
  for await (const event of nativeEvents(read, `/api/v1/issues/${issue}`)) {
    if (
      event.type !== "ask.opened" ||
      event.id <= writeId ||
      event.issue_key !== issue ||
      event.artifact_id !== null
    )
      continue;
    const ask = asObject(event.payload);
    if (
      typeof ask?.id !== "string" ||
      askIdPattern.exec(ask.id)?.[0] !== ask.id ||
      ask.restored === true ||
      !Array.isArray(ask.options)
    )
      continue;
    for (const raw of ask.options) {
      const { label, description } = asObject(raw) ?? {};
      if (typeof label !== "string" || !editLabel.test(label) || typeof description !== "string")
        continue;
      const keep = splitPublicLearningKeepOption(description);
      if (keep?.target.startsWith(versionTarget)) {
        yield { askId: ask.id, openingId: event.id, label };
      }
    }
  }
}
