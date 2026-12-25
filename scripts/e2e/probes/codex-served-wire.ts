import assert from "node:assert/strict";
import { appendFileSync, chmodSync } from "node:fs";
import { createServer } from "node:http";
import { createRequire } from "node:module";
import { join } from "node:path";
import { once } from "node:events";

interface Packet {
  id?: string | number;
  method?: string;
  params?: Record<string, unknown>;
  result?: unknown;
  error?: unknown;
}

export interface Capture {
  connection: number;
  direction: string;
  packet: Packet;
}

function jsonPacket(data: Buffer): Packet {
  const value: unknown = JSON.parse(data.toString());
  assert(value && typeof value === "object" && !Array.isArray(value), "expected a JSON-RPC packet");
  if ("id" in value) assert(typeof value.id === "number" || typeof value.id === "string");
  if ("method" in value) assert(typeof value.method === "string");
  if ("params" in value) assert(value.params && typeof value.params === "object" && !Array.isArray(value.params));
  return value;
}

export function wire(deps: string, output: string) {
  const WebSocket = createRequire(join(deps, "package.json"))("ws");
  const address = (socket: string) => `ws+unix://${socket}:/`;

  async function tap(label: string, socket: string, target: string) {
    const http = createServer();
    const listener = new WebSocket.WebSocketServer({ server: http, perMessageDeflate: false });
    const upstreams = new Set<InstanceType<typeof WebSocket>>();
    const packets: Capture[] = [];
    let connectionCount = 0;
    function record(connection: number, direction: string, data: Buffer, binary: boolean) {
      assert(!binary, `${label}: unexpected binary WebSocket message`);
      const entry = { connection, direction, packet: jsonPacket(data) };
      packets.push(entry);
      appendFileSync(join(output, `${label}.wire.jsonl`), `${JSON.stringify(entry)}\n`, { mode: 0o600 });
    }
    listener.on("connection", (client: InstanceType<typeof WebSocket>) => {
      const connection = ++connectionCount;
      const upstream = new WebSocket(address(target), { perMessageDeflate: false });
      upstreams.add(upstream);
      const waiting: Buffer[] = [];
      client.on("message", (data: Buffer, binary: boolean) => {
        record(connection, "client", data, binary);
        if (upstream.readyState === WebSocket.OPEN) upstream.send(data, { binary });
        else if (upstream.readyState === WebSocket.CONNECTING) waiting.push(data);
      });
      upstream.on("open", () => {
        for (const data of waiting) upstream.send(data, { binary: false });
        waiting.length = 0;
      });
      upstream.on("message", (data: Buffer, binary: boolean) => {
        record(connection, "server", data, binary);
        if (client.readyState === WebSocket.OPEN) client.send(data, { binary });
      });
      client.on("error", () => upstream.terminate());
      client.on("close", () => upstream.terminate());
      upstream.on("error", (error: Error) => {
        appendFileSync(join(output, `${label}.wire.errors`), `${error.stack}\n`);
        client.terminate();
      });
      upstream.on("close", () => {
        upstreams.delete(upstream);
        client.terminate();
      });
    });
    http.listen(socket);
    await once(http, "listening");
    chmodSync(socket, 0o600);
    return {
      packets,
      async close() {
        for (const client of listener.clients) client.terminate();
        for (const upstream of upstreams) upstream.terminate();
        const closed = once(http, "close");
        listener.close();
        http.close();
        await closed;
      },
    };
  }

  async function rpc(label: string, socket: string) {
    const client = new WebSocket(address(socket), { perMessageDeflate: false, handshakeTimeout: 10_000 });
    await once(client, "open");
    let id = 0;
    const pending = new Map<number, (response: Packet) => void>();
    client.on("message", (data: Buffer) => {
      const response = jsonPacket(data);
      appendFileSync(join(output, `${label}.rpc.jsonl`), `${JSON.stringify(response)}\n`, { mode: 0o600 });
      if (typeof response.id === "number") pending.get(response.id)?.(response);
    });
    client.on("error", (error: Error) => appendFileSync(join(output, `${label}.wire.errors`), `${error.stack}\n`));
    const send = (packet: object) => client.send(JSON.stringify(packet));
    async function request(method: string, params: object) {
      const requestId = ++id;
      const { promise, resolve, reject } = Promise.withResolvers<Packet>();
      pending.set(requestId, resolve);
      const timer = setTimeout(() => reject(new Error(`${label}: no reply to ${method}`)), 25_000);
      try {
        send({ id: requestId, method, params });
        const response = await promise;
        assert(!response.error, `${label} ${method}: ${JSON.stringify(response.error)}`);
        return response.result;
      } finally {
        clearTimeout(timer);
        pending.delete(requestId);
      }
    }
    try {
      await request("initialize", { clientInfo: { name: "served-probe", version: "1" }, capabilities: { experimentalApi: true } });
      send({ method: "initialized", params: {} });
      return { request, close: () => client.terminate() };
    } catch (error) {
      client.terminate();
      throw error;
    }
  }

  return { tap, rpc };
}
