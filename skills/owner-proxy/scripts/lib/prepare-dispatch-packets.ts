import { tmpdir } from "node:os";
import type { WorkItem } from "../kinds/registry.ts";
import type { ProxyConfig } from "./config.ts";
import { writeDispatchPackets } from "./dispatch-packets.ts";
import { describeDispatchItem, dispatchFacts, dispatchGet } from "./judge-packet.ts";
import { readWork } from "./judge-work.ts";
import { asObject } from "./json.ts";

export async function prepareDispatchPackets(work: WorkItem, config: ProxyConfig): Promise<string> {
  const described = await describeDispatchItem(work.item);
  const item = { ...described, revision: readWork(work).revision };
  const returned = asObject(await dispatchGet(`/api/v1/asks/${item.id}`));
  const ask = asObject(returned?.ask);
  if (ask?.id !== item.id) throw new Error(`Dispatch did not return ${work.item}`);
  const comments = await dispatchGet(`/api/v1/issues/${item.issue}/comments`, item.evidence_at);
  if (!Array.isArray(comments)) throw new Error(`Dispatch did not return the comments for ${item.issue}`);
  const facts = await dispatchFacts(item, config.owner.email);
  return await writeDispatchPackets(tmpdir(), item, facts, ask, comments);
}
