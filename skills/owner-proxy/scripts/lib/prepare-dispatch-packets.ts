import { tmpdir } from "node:os";
import { type DispatchRead, readAsDispatchOwner } from "../kinds/dispatch/transport.ts";
import type { WorkItem } from "../kinds/registry.ts";
import type { ProxyConfig } from "./config.ts";
import { dispatchAskTarget } from "./dispatch-ask.ts";
import { dispatchItemRoot } from "./dispatch-item-evidence.ts";
import { writeDispatchPackets } from "./dispatch-packets.ts";
import {
  type DispatchItem,
  decisionEvidenceCut,
  describeDispatchItem,
  readDispatchAskAtArrival,
  UnreadableDispatchWording,
} from "./dispatch-request.ts";
import { DISPATCH_QUESTION_SUBJECT, dispatchFacts } from "./judge-packet.ts";
import {
  isUnreadableJudgeRead,
  UnreadableJudgeFact,
  withJudgeRead,
} from "./judge-read-failures.ts";
import { type JudgeWork, readWork } from "./judge-work.ts";
import { matchesPacketBinding, requestBinding } from "./request-binding.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";

function sealDispatchItem(item: DispatchItem): DispatchItem {
  return { ...item, evidence_at: decisionEvidenceCut(item) };
}

function writeUnreadableDispatchPacket(item: DispatchItem, reason: string): Promise<string> {
  const subject =
    item.kind === "questions" ? DISPATCH_QUESTION_SUBJECT : "Assess the Dispatch approval request.";
  return writeDispatchPackets(
    tmpdir(),
    sealDispatchItem(item),
    { subject, evidence: [], cannotRead: reason },
    {},
    []
  );
}

function queuedDispatchItem(work: JudgeWork): DispatchItem {
  const expected = requestBinding(work);
  const { kind, arrived, request_seq } = expected;
  const target = dispatchAskTarget(expected.item);
  if (
    (kind !== "approvals" && kind !== "questions") ||
    arrived === null ||
    target.project !== expected.project ||
    (kind === "approvals" && request_seq === undefined)
  ) {
    throw new Error("The queued item does not bind to an exact Dispatch request");
  }
  return { ...target, ...expected, kind, arrived, revision: work.revision, documents: [] };
}

export function prepareUnreadableDispatchPacket(work: JudgeWork, reason: string): Promise<string> {
  return writeUnreadableDispatchPacket(queuedDispatchItem(work), reason);
}

export async function prepareDispatchPackets(
  work: WorkItem,
  config: ProxyConfig,
  ownerRead: DispatchRead = readAsDispatchOwner,
  now: () => Date = () => new Date()
): Promise<string> {
  const expected = queuedDispatchItem(readWork(work));
  const readFor =
    (phase = "") =>
    (path: string, cut?: string) => {
      const datedPath = cut
        ? `${path}${path.includes("?") ? "&" : "?"}as_of=${encodeURIComponent(cut)}`
        : path;
      return withJudgeRead(
        config,
        expected,
        `${phase}${datedPath}`,
        async () => {
          const result = await ownerRead(config, datedPath, cut);
          if (cut && result === undefined)
            throw new UnreadableJudgeFact(
              `Dispatch did not confirm the evidence cutoff for ${path}`
            );
          return result;
        },
        now,
        (error) => !(error instanceof WakeDeadlineExceeded)
      );
    };
  const read = readFor();
  let item = expected;
  try {
    const opened = await describeDispatchItem(expected.item, read);
    if (!matchesPacketBinding(expected, opened))
      throw new UnreadableJudgeFact(
        `The Dispatch item revision moved before judgement: ${expected.item}`
      );
    item = opened;
    const sealed = sealDispatchItem(item);
    const ask = await readDispatchAskAtArrival(item, read);
    const facts = await dispatchFacts(sealed, config.owner.email, { read, ask });
    if (facts.cannotRead) return writeUnreadableDispatchPacket(item, facts.cannotRead);
    const commentsPath = `${dispatchItemRoot(item).path}/comments`;
    const comments = await read(commentsPath);
    if (!Array.isArray(comments))
      throw new UnreadableJudgeFact(`Dispatch did not return the comments at ${commentsPath}`);
    const latest = await describeDispatchItem(item.item, readFor("closing request check "));
    if (!matchesPacketBinding(item, latest))
      throw new UnreadableJudgeFact(
        `The Dispatch item revision moved while preparing judgement packets: ${item.item}`
      );
    return writeDispatchPackets(tmpdir(), sealed, facts, ask, comments);
  } catch (error) {
    if (!isUnreadableJudgeRead(error)) throw error;
    const reason =
      error instanceof UnreadableDispatchWording
        ? `${error.message} at ${item.arrived}`
        : error.message;
    return writeUnreadableDispatchPacket(item, reason);
  }
}
