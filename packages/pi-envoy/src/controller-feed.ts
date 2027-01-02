import { setTimeout as pause } from "node:timers/promises";
import {
  ControllerFeedEventPayloadSchema,
  canonicalTopic,
  ROLE_TOPIC_PREFIX,
  roleProject,
  roleSubject,
} from "@legion/contracts";
import { lazySchema } from "@legion/contracts/lazy-schema";
import type { InboundEnvelope } from "@legion/envoy-client/delivery";
import { DispatchServiceError } from "@legion/envoy-client/dispatch-http";
import { customEntries } from "@legion/pi-shared/custom-entry";
import { z } from "zod";

const manifestHeader = /* @__PURE__ */ lazySchema("manifestHeader", () =>
  z
    .object({
      type: z.literal("controller.feed"),
      payload: z.object({ parts: z.unknown() }).passthrough(),
      project: z.string().min(1),
    })
    .passthrough()
);

const manifestShape = /* @__PURE__ */ lazySchema("manifestShape", () =>
  manifestHeader.extend({
    id: z.number().int().positive(),
    project: z.string().min(1),
    actor: z.object({ kind: z.literal("system"), id: z.literal("controller-feed") }),
    payload: z.object({
      project: z.string(),
      parts: z.object({
        changes: z.number().int().positive(),
        text_bytes: z.number().int().positive(),
      }),
    }),
  })
);

type FeedManifest = { envelope: InboundEnvelope; event: z.infer<typeof manifestShape> };
export type ControllerFeed = { role: string; manifest?: FeedManifest };

export const CONTROLLER_FEED_WRITTEN_ENTRY = "envoy-controller-feed-written";

const ControllerFeedWrittenData = /* @__PURE__ */ lazySchema("ControllerFeedWrittenData", () =>
  z.object({
    session_id: z.string(),
    digest: z.string().regex(/^[a-f0-9]{64}$/),
  })
);

export function readWrittenControllerFeeds(
  entries: readonly unknown[],
  sessionID: string
): Set<string> {
  const written = new Set<string>();
  for (const data of customEntries(entries, CONTROLLER_FEED_WRITTEN_ENTRY)) {
    const parsed = ControllerFeedWrittenData.safeParse(data);
    if (parsed.success && parsed.data.session_id === sessionID) written.add(parsed.data.digest);
  }
  return written;
}

export function readControllerFeed(
  envelope: InboundEnvelope | undefined
): ControllerFeed | "invalid" | undefined {
  const topic = envelope?.topic === undefined ? "" : canonicalTopic(envelope.topic).canonical;
  const lane = topic.startsWith(ROLE_TOPIC_PREFIX) ? topic.slice(topic.lastIndexOf(".") + 1) : "";
  if (
    envelope?.source !== "dispatch" ||
    envelope.payload === undefined ||
    !lane.startsWith("legion-") ||
    !lane.endsWith("-controller")
  ) {
    return undefined;
  }
  let data: unknown;
  try {
    data = JSON.parse(envelope.payload);
  } catch {
    return undefined;
  }
  const header = manifestHeader.safeParse(data);
  if (!header.success) return undefined;
  const role = `legion-${header.data.project.toLowerCase()}-controller`;
  if (topic !== roleSubject(roleProject(role), role)) return "invalid";
  if (!Object.hasOwn(header.data.payload, "parts")) return { role };
  const manifest = manifestShape.safeParse(data);
  if (!manifest.success) return "invalid";
  const event = manifest.data;
  if (
    envelope.source_event_id !== String(event.id) ||
    envelope.event_id !== `dispatch-${event.id}` ||
    event.project !== event.payload.project
  ) {
    return "invalid";
  }
  return { role, manifest: { envelope, event } };
}

const partSize = 16 << 10;
const partShape = /* @__PURE__ */ lazySchema("partShape", () =>
  z.object({
    offset: z.number().int().nonnegative(),
    total_bytes: z.number().int().positive(),
    data: z.string().max(Math.ceil(partSize / 3) * 4),
  })
);

async function readPartWhileOpen(
  read: () => Promise<unknown>,
  relayOpen: () => boolean
): Promise<unknown> {
  let delay = 100;
  while (relayOpen()) {
    try {
      return await read();
    } catch (error) {
      if (
        error instanceof DispatchServiceError &&
        error.status < 500 &&
        error.status !== 408 &&
        error.status !== 429
      ) {
        throw error;
      }
      if (!relayOpen()) break;
      await pause(delay, undefined, { ref: false });
      delay = Math.min(2000, delay * 2);
    }
  }
  throw new Error("the controller relay was replaced");
}

export async function assembleControllerFeed(
  manifest: FeedManifest,
  readPart: (id: string, offset: number, project: string) => Promise<unknown>,
  relayOpen: () => boolean
): Promise<string> {
  const { envelope, event } = manifest;
  const chunks: Buffer[] = [];
  let offset = 0;
  let total: number | undefined;
  do {
    const answer = partShape.parse(
      await readPartWhileOpen(() => readPart(String(event.id), offset, event.project), relayOpen)
    );
    if (answer.offset !== offset || (total !== undefined && total !== answer.total_bytes)) {
      throw new Error("the controller feed parts disagree about their position or length");
    }
    total = answer.total_bytes;
    const chunk = Buffer.from(answer.data, "base64");
    if (
      chunk.length === 0 ||
      chunk.length !== Math.min(partSize, total - offset) ||
      chunk.toString("base64") !== answer.data
    ) {
      throw new Error("the controller feed part is incomplete or has invalid bytes");
    }
    chunks.push(chunk);
    offset += chunk.length;
  } while (offset < total);
  if (!relayOpen()) throw new Error("the controller relay was replaced");
  const body = new TextDecoder("utf-8", { fatal: true }).decode(Buffer.concat(chunks, total));
  const parsed = ControllerFeedEventPayloadSchema.parse(JSON.parse(body));
  const { changes, text_bytes: textBytes } = event.payload.parts;
  if (
    parsed.project !== event.project ||
    parsed.changes.length !== changes ||
    Buffer.byteLength(parsed.text) !== textBytes
  ) {
    throw new Error("the assembled controller feed does not match its manifest");
  }
  return JSON.stringify({
    ...envelope,
    payload: JSON.stringify({ ...event, quiet: false, payload: parsed }),
  });
}
