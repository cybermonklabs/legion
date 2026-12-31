import { tmpdir } from "node:os";
import { isDeepStrictEqual } from "node:util";
import { type DispatchRead, readAsDispatchOwner } from "../kinds/dispatch/transport.ts";
import type { WorkItem } from "../kinds/registry.ts";
import type { ProxyConfig } from "./config.ts";
import { dispatchItemRoot } from "./dispatch-ask.ts";
import { writeDispatchPackets } from "./dispatch-packets.ts";
import {
  decisionEvidenceCut,
  describeDispatchItem,
  readDispatchAskAtArrival,
  sameDispatchRevision,
} from "./dispatch-request.ts";
import { dispatchFacts } from "./judge-packet.ts";
import { readWork } from "./judge-work.ts";

export async function prepareDispatchPackets(
  work: WorkItem,
  config: ProxyConfig,
  ownerRead: DispatchRead = readAsDispatchOwner
): Promise<string> {
  const read = async (path: string, cut?: string) => {
    if (!cut) return ownerRead(config, path);
    const datedPath = `${path}${path.includes("?") ? "&" : "?"}as_of=${encodeURIComponent(cut)}`;
    const result = await ownerRead(config, datedPath, cut);
    if (result === undefined)
      throw new Error(`Dispatch did not confirm the evidence cutoff for ${path}`);
    return result;
  };
  const item = await describeDispatchItem(work.item, read);
  const expected = readWork(work);
  if (
    item.kind !== expected.kind ||
    item.project !== expected.project ||
    !isDeepStrictEqual(item.revision, expected.revision)
  ) {
    throw new Error("The Dispatch item revision moved before judgement");
  }
  const ask = await readDispatchAskAtArrival(item, read);
  const comments = await read(`${dispatchItemRoot(item).path}/comments`);
  if (!Array.isArray(comments))
    throw new Error(`Dispatch did not return the comments for ${item.item}`);
  const sealed = { ...item, evidence_at: decisionEvidenceCut(item) };
  const facts = await dispatchFacts(sealed, config.owner.email, { read, ask });
  const latest = await describeDispatchItem(work.item, read);
  if (!sameDispatchRevision(item, latest)) {
    throw new Error("The Dispatch item revision moved while preparing judgement packets");
  }
  return writeDispatchPackets(tmpdir(), sealed, facts, ask, comments);
}
