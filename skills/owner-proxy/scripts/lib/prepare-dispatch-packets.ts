import { tmpdir } from "node:os";
import { isDeepStrictEqual } from "node:util";
import { type DispatchRead, readAsDispatchOwner } from "../kinds/dispatch/transport.ts";
import type { WorkItem } from "../kinds/registry.ts";
import type { ProxyConfig } from "./config.ts";
import { dispatchItemRoot } from "./dispatch-ask.ts";
import { writeDispatchPackets } from "./dispatch-packets.ts";
import { decisionEvidenceCut, dispatchFacts, readDispatchItem } from "./judge-packet.ts";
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
  const { item, ask } = await readDispatchItem(work.item, read);
  const expected = readWork(work);
  if (
    item.kind !== expected.kind ||
    item.project !== expected.project ||
    !isDeepStrictEqual(item.revision, expected.revision)
  ) {
    throw new Error("The Dispatch item revision moved before judgement");
  }
  const comments = await read(`${dispatchItemRoot(item).path}/comments`, item.evidence_at);
  if (!Array.isArray(comments))
    throw new Error(`Dispatch did not return the comments for ${item.item}`);
  const factsItem =
    item.kind === "questions" ? { ...item, evidence_at: decisionEvidenceCut(item) } : item;
  const facts = await dispatchFacts(factsItem, config.owner.email, {
    read,
    ask,
    ...(item.kind !== "questions" && { comments }),
  });
  return writeDispatchPackets(tmpdir(), factsItem, facts, ask, comments);
}
