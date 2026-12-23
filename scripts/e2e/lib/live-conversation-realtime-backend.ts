import { randomUUID } from "node:crypto";
import { appendFileSync, mkdirSync, writeFileSync } from "node:fs";
import { resolve } from "node:path";
import type { ServerWebSocket } from "bun";
import { blocks, type Fields, fields } from "./live-conversation-runtime";

type Mode = "handoff" | "tail";
type Connection = { id: string; initialized: boolean };
type Socket = ServerWebSocket<Connection>;

export function startLocalRealtimeBackend(evidenceDirectory: string): {
  baseUrl: string;
  sentFramesFile: string;
  arm(mode: "handoff" | "tail"): void;
  close(): Promise<void>;
} {
  mkdirSync(evidenceDirectory, { recursive: true });
  const sentFramesFile = resolve(evidenceDirectory, "local-realtime-sent-frames.jsonl");
  writeFileSync(
    sentFramesFile,
    `${JSON.stringify({
      timestamp: new Date().toISOString(),
      backend: "local realtime backend",
      realtimeModel: null,
      protocol: "Codex 0.154.0 realtime v2",
    })}\n`,
    { flag: "wx", mode: 0o600 }
  );
  let pending: Mode | undefined;
  let failure: Error | undefined;
  let closing: Promise<void> | undefined;

  function send(socket: Socket, frame: Fields): void {
    const payload = JSON.stringify(frame);
    const timestamp = new Date().toISOString();
    if (socket.sendText(payload) === 0) throw new Error("Realtime server frame was not sent");
    appendFileSync(
      sentFramesFile,
      `${JSON.stringify({ timestamp, connectionId: socket.data.id, action: "sent", frame })}\n`
    );
  }

  function receive(socket: Socket, payload: string): void {
    let event: Fields;
    try {
      event = fields(JSON.parse(payload));
    } catch {
      throw new Error("Realtime client sent invalid JSON");
    }
    if (typeof event.type !== "string") throw new Error("Realtime client event has no type");
    if (event.type === "session.update") {
      if (fields(event.session).type !== "realtime") {
        throw new Error("Expected a realtime v2 session.update");
      }
      send(socket, { type: "session.updated", session: { id: randomUUID() } });
      socket.data.initialized = true;
      return;
    }
    if (!socket.data.initialized) throw new Error("Expected session.update before client events");
    if (event.type === "response.create") return;
    if (event.type !== "conversation.item.create") {
      throw new Error("Unsupported realtime client event type");
    }
    const item = fields(event.item);
    if (item.type === "function_call_output") {
      if (typeof item.call_id !== "string" || typeof item.output !== "string") {
        throw new Error("Malformed realtime function_call_output");
      }
      return;
    }
    if (item.type !== "message" || item.role !== "user") {
      throw new Error("Expected a native realtime user message or function_call_output");
    }
    const content = blocks(item.content);
    if (content.length === 0) throw new Error("Realtime user message has no text content");
    const parts: string[] = [];
    for (const part of content) {
      if (part.type !== "input_text" || typeof part.text !== "string") {
        throw new Error("Expected input_text in realtime user message");
      }
      parts.push(part.text);
    }
    const text = parts.join("\n");
    if (text.startsWith("[BACKEND] ")) return;
    if (!text.startsWith("[USER] ")) throw new Error("Realtime user message has no [USER] prefix");
    if (pending === undefined) return;
    if (pending === "handoff") {
      send(socket, {
        type: "conversation.item.done",
        item: {
          type: "function_call",
          name: "background_agent",
          id: randomUUID(),
          call_id: randomUUID(),
          arguments: JSON.stringify({ prompt: text }),
        },
      });
    } else {
      send(socket, {
        type: "conversation.item.input_audio_transcription.completed",
        item_id: randomUUID(),
        transcript: text,
      });
    }
    pending = undefined;
  }

  const server = Bun.serve<Connection>({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request, server) {
      if (new URL(request.url).pathname !== "/v1/realtime") {
        return new Response("Only the local realtime WebSocket endpoint is available", {
          status: 404,
        });
      }
      if (request.method !== "GET") {
        return new Response("Realtime WebSocket upgrade requires GET", {
          status: 405,
          headers: { Allow: "GET" },
        });
      }
      if (request.headers.get("upgrade")?.toLowerCase() !== "websocket") {
        return new Response("Realtime WebSocket upgrade required", {
          status: 426,
          headers: { Upgrade: "websocket" },
        });
      }
      if (closing || failure) {
        return new Response("Local realtime backend unavailable", { status: 503 });
      }
      if (server.upgrade(request, { data: { id: randomUUID(), initialized: false } })) return;
      return new Response("Realtime WebSocket upgrade refused", { status: 400 });
    },
    websocket: {
      message(socket, payload) {
        if (closing || failure) {
          socket.close(1011, "Local realtime backend unavailable");
          return;
        }
        try {
          if (typeof payload !== "string") throw new Error("Realtime client sent a binary frame");
          receive(socket, payload);
        } catch (error) {
          failure = error instanceof Error ? error : new Error("Local realtime backend failed");
          socket.close(1011, "Local realtime backend failed");
        }
      },
    },
  });

  return {
    baseUrl: `${server.url.origin}/v1`,
    sentFramesFile,
    arm(mode) {
      if (closing) throw new Error("Local realtime backend is closing");
      if (failure) throw failure;
      if (pending !== undefined) throw new Error("A local realtime action is already armed");
      pending = mode;
    },
    close() {
      closing ??= (async () => {
        await server.stop(true);
        if (failure) throw failure;
        if (pending !== undefined) {
          throw new Error("Local realtime backend closed with an armed action");
        }
      })();
      return closing;
    },
  };
}
