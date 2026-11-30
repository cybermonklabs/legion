// What INFRA-6536's two files of rows on the real Oh My Pi (`extensions/infra-6536-*-omp.test.ts`)
// share: the model of every row, the extension with pi-codegraph's hook, the gateway's answer with
// the cache use every main reply reports, what a row reads of a request, and the step that hands
// a pane one Envoy card on its claim's role lane.
import * as path from "node:path";
import {
  type Block,
  type Cleanup,
  deleteRelayCapturingStreams,
  messageStream,
  type PaneStep,
  type Request,
  roleLaneEnvelope,
  sendRelayFrame,
} from "@legion/pi-shared/test/omp-harness";
import { until } from "@legion/test-fixtures/wait";
import { connect, headers, StringCodec } from "nats";
import { SYSTEM_PROMPT_HOOK_BLOCK } from "./system-prompt-block-hook";

/** The model of every row: an id whose catalog rule binds thinking to the prompt prefix. */
export const MODEL = "claude-opus-5-5";

/** The extension with pi-codegraph's hook, loaded before pi-envoy and pi-legion. */
export const HOOK_EXTENSION = path.resolve(import.meta.dir, "system-prompt-block-hook.ts");

/** What each main reply says it did with the prompt cache: any read or write leaves a live entry. */
const CACHE_USE = { read: 4096, write: 256 } as const;

/** The gateway's answer to one request: `blocks`, with the cache use every main reply reports
 *  unless `cache` is false. */
export function streamed(blocks: readonly Block[], id: string, cache = true): Response {
  return new Response(messageStream(blocks, id, cache ? { cache: CACHE_USE } : {}), {
    headers: { "content-type": "text/event-stream" },
  });
}

/** The text of every message of a request, as JSON: where a card's summary or a prompt is found. */
export function conversation(request: Request): string {
  return JSON.stringify(request.body.messages ?? null);
}

/** A request's system prompt blocks, as text. */
export function systemBlocks(request: Request): string[] {
  const system = request.body.system;
  const blocks: unknown[] =
    typeof system === "string" ? [system] : Array.isArray(system) ? system : [];
  return blocks.map((block) =>
    typeof block === "string"
      ? block
      : typeof block === "object" && block !== null && "text" in block
        ? String(block.text)
        : ""
  );
}

/** How many times the hook's block is in a request's system prompt. */
export function hookBlocks(request: Request): number {
  return systemBlocks(request).reduce(
    (count, text) => count + text.split(SYSTEM_PROMPT_HOOK_BLOCK).length - 1,
    0
  );
}

/** What a case names of one card once the session has registered: the frame's stream sequence,
 *  and the label its message key is minted from (`roleLaneEnvelope`). */
export interface CardFrame {
  readonly seq: number;
  readonly label: string;
}

/** A step that hands the session one Envoy card carrying `summary`, its frame as `frame` names it. */
export type CardStep = (summary: string, frame: () => CardFrame) => PaneStep;

/**
 * Connects to the NATS server `nats` for a case's cards, closed at the case's cleanup, and returns
 * the case's card step: a step that hands the session one Envoy card published to the role topic
 * `topic`, relayed on the session's own subject as the listener relays it, once the session has
 * registered with the listener.
 */
export async function roleLaneCards(
  nats: string,
  topic: string,
  cleanup: Cleanup
): Promise<CardStep> {
  const connection = await connect({ servers: nats });
  cleanup.push(() => connection.close());
  // No stream another suite left on this server may answer the frames
  // (`deleteRelayCapturingStreams`).
  await deleteRelayCapturingStreams(connection);
  const codec = StringCodec();
  return (summary, frame) => async (requests) => {
    // The newest registration's session: the one the listener relays to.
    const sessionID = await until("the pane to register with the Envoy listener", () =>
      requests
        .filter((request) => request.path === "/v1/interests/subscribe")
        .map((request) => request.body.session_id)
        .filter((id): id is string => typeof id === "string" && id !== "")
        .at(-1)
    );
    const { seq, label } = frame();
    await sendRelayFrame({
      connection,
      newHeaders: headers,
      sessionID,
      subject: `notifications.agent.${sessionID}`,
      seq,
      payload: codec.encode(roleLaneEnvelope(topic, summary, label)),
    });
  };
}
