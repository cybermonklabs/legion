import { join } from "node:path";
import { isDeepStrictEqual } from "node:util";
import { type DispatchRead, readAsDispatchOwner } from "../kinds/dispatch/transport.ts";
import type { WorkItem } from "../kinds/registry.ts";
import type { ProxyConfig } from "./config.ts";
import { dispatchItemRoot } from "./dispatch-ask-target.ts";
import { writeDispatchPackets } from "./dispatch-packets.ts";
import { dispatchFacts, readDispatchItem } from "./judge-packet.ts";
import { ownerProxyStateDirectory } from "./judge-runtime.ts";
import { readWork } from "./judge-work.ts";

export async function prepareDispatchPackets(work: WorkItem, config: ProxyConfig, ownerRead: DispatchRead = readAsDispatchOwner): Promise<string> {
  const read = (path: string, cut?: string) => ownerRead(config, cut
    ? `${path}${path.includes("?") ? "&" : "?"}as_of=${encodeURIComponent(cut)}` : path);
  const { item, ask } = await readDispatchItem(work.item, read);
  const expected = readWork(work);
  if (item.kind !== expected.kind || item.project !== expected.project || !isDeepStrictEqual(item.revision, expected.revision)) {
    throw new Error("The Dispatch item revision moved before judgement");
  }
  const comments = await read(`${dispatchItemRoot(item).path}/comments`, item.evidence_at);
  if (!Array.isArray(comments)) throw new Error(`Dispatch did not return the comments for ${item.item}`);
  const facts = await dispatchFacts(item, config.owner.email, { read, ask, comments });
  return await writeDispatchPackets(join(ownerProxyStateDirectory(), "packets"), item, facts, ask, comments);
}
