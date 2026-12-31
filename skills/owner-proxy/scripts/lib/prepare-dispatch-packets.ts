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
import { DISPATCH_QUESTION_SUBJECT, dispatchFacts, type JudgeFacts } from "./judge-packet.ts";
import { PersistentJudgeReadFailure, withJudgeRead } from "./judge-read-failures.ts";
import { readWork } from "./judge-work.ts";
import { matchesPacketBinding, requestBinding } from "./request-binding.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";

function sealDispatchItem(item: DispatchItem): DispatchItem {
  return { ...item, evidence_at: decisionEvidenceCut(item) };
}

function unreadableFacts(item: DispatchItem, reason: string): JudgeFacts {
  return {
    subject:
      item.kind === "questions"
        ? DISPATCH_QUESTION_SUBJECT
        : "Assess the Dispatch approval request.",
    evidence: [],
    cannotRead: reason,
  };
}

export async function prepareDispatchPackets(
  work: WorkItem,
  config: ProxyConfig,
  ownerRead: DispatchRead = readAsDispatchOwner,
  now: () => Date = () => new Date()
): Promise<string> {
  const queued = readWork(work);
  const expected = requestBinding(queued);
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
            throw new Error(`Dispatch did not confirm the evidence cutoff for ${path}`);
          return result;
        },
        now,
        (error) => !(error instanceof WakeDeadlineExceeded)
      );
    };
  const read = readFor();
  let sealed: DispatchItem | undefined;
  try {
    const item = await describeDispatchItem(work.item, read);
    if (!matchesPacketBinding(expected, item))
      throw new Error("The Dispatch item revision moved before judgement");
    sealed = sealDispatchItem(item);
    let ask: Record<string, unknown> | undefined;
    let facts: JudgeFacts;
    try {
      ask = await readDispatchAskAtArrival(item, read);
      facts = await dispatchFacts(sealed, config.owner.email, { read, ask });
    } catch (error) {
      if (!(error instanceof UnreadableDispatchWording)) throw error;
      facts = unreadableFacts(sealed, `${error.message} at ${item.arrived}`);
    }
    const comments = facts.cannotRead ? [] : await read(`${dispatchItemRoot(item).path}/comments`);
    if (!Array.isArray(comments))
      throw new Error(`Dispatch did not return the comments for ${item.item}`);
    const latest = await describeDispatchItem(work.item, readFor("closing request check "));
    if (!matchesPacketBinding(item, latest))
      throw new Error("The Dispatch item revision moved while preparing judgement packets");
    return writeDispatchPackets(
      tmpdir(),
      sealed,
      facts,
      facts.cannotRead ? {} : (ask ?? {}),
      comments
    );
  } catch (error) {
    if (!(error instanceof PersistentJudgeReadFailure)) throw error;
    sealed ??= sealDispatchItem({
      ...target,
      ...expected,
      kind,
      arrived,
      revision: queued.revision,
      documents: [],
    });
    return writeDispatchPackets(tmpdir(), sealed, unreadableFacts(sealed, error.message), {}, []);
  }
}
