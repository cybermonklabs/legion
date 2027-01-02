import { createConnection, createServer, type Socket } from "node:net";
const WT = process.env["LEGION_WORKTREE"] ?? process.cwd();
const core = await import(`${WT}/packages/envoy-client/node_modules/@nats-io/nats-core/lib/mod.js`);
const node = await import(`${WT}/packages/envoy-client/node_modules/@nats-io/transport-node/lib/mod.js`);

const INFO = `INFO ${JSON.stringify({ server_id: "x", version: "2.10.29", max_payload: 1048576, headers: true, proto: 1 })}\r\n`;

type Mode = "good" | "no-upgrade" | "no-info" | "no-pong" | "refuse" | "close-after-info" | "end-after-pong" | "reset-after-pong" | "later-after-pong";
let mode: Mode = "good";
let accepted = 0;
const sockets = new Set<Socket>();

function natsSide(send: (text: string) => void, close: (how?: string) => void, open: Mode) {
  if (open === "no-info") return () => undefined;
  send(INFO);
  if (open === "close-after-info") close();
  return (text: string) => {
    if (open === "no-pong") return;
    if (!text.includes("PING")) return;
    send("PONG\r\n");
    if (open === "end-after-pong") close("end");
    if (open === "reset-after-pong") close("reset");
    if (open === "later-after-pong") setTimeout(() => close("reset"), Math.random() * 3);
  };
}

const ws = Bun.serve<{ on: (text: string) => void }, never>({
  port: 0,
  hostname: "127.0.0.1",
  fetch: (request, server) =>
    server.upgrade(request, { data: { on: () => undefined } }) ? undefined : new Response("no", { status: 400 }),
  websocket: {
    open(socket) {
      socket.data.on = natsSide((text) => socket.send(new TextEncoder().encode(text)), (how) => (how === "reset" ? socket.terminate() : socket.close()), mode);
    },
    message(socket, data) {
      socket.data.on(typeof data === "string" ? data : new TextDecoder().decode(data));
    },
  },
});

const wsGate = createServer((client) => {
  accepted += 1;
  sockets.add(client);
  client.on("error", () => undefined);
  client.on("close", () => sockets.delete(client));
  if (mode === "refuse") return void client.destroy();
  if (mode === "no-upgrade") return void client.on("data", () => undefined);
  const up = createConnection(ws.port as number, "127.0.0.1");
  up.on("error", () => undefined);
  client.pipe(up);
  up.pipe(client);
  client.on("close", () => up.destroy());
  up.on("close", () => client.destroy());
});
const tcp = createServer((client) => {
  accepted += 1;
  sockets.add(client);
  client.on("error", () => undefined);
  client.on("close", () => sockets.delete(client));
  if (mode === "refuse") return void client.destroy();
  if (mode === "no-upgrade") return void client.on("data", () => undefined);
  const on = natsSide((text) => client.write(text), (how) => (how === "reset" ? client.destroy() : client.end()), mode);
  client.on("data", (chunk) => on(chunk.toString("latin1")));
});
const listen = (server: ReturnType<typeof createServer>) =>
  new Promise<number>((done) =>
    server.listen(0, "127.0.0.1", () => done((server.address() as { port: number }).port))
  );
const ports = { ws: await listen(wsGate), tcp: await listen(tcp) };

for (const kind of ["tcp", "ws"] as const) {
  for (const bad of ["end-after-pong", "reset-after-pong", "later-after-pong"] as const) {
    mode = "good";
    const url = `${kind === "ws" ? "ws" : "nats"}://127.0.0.1:${ports[kind]}`;
    const dial = kind === "ws" ? core.wsconnect : node.connect;
    const nc = await dial({
      servers: [url],
      timeout: 300,
      reconnect: true,
      maxReconnectAttempts: -1,
      reconnectTimeWait: 20,
      pingInterval: 100,
      maxPingOut: 2,
    });
    const seen: string[] = [];
    void (async () => {
      for await (const status of nc.status()) seen.push(status.type);
    })();
    mode = bad;
    const before = accepted;
    for (const socket of sockets) socket.destroy();
    await Bun.sleep(3_000);
    const during = accepted - before;
    mode = "good";
    await Bun.sleep(1_500);
    const back = seen.includes("reconnect");
    const closing = nc.close().then(() => "closed");
    const closed = await Promise.race([closing, Bun.sleep(4_000).then(() => "close() did not end in 4 s")]);
    console.log(
      `${kind} ${bad}: dials in 3 s ${during}; disconnect seen ${seen.includes("disconnect")}; back after the server is good again ${back}; ${closed}`
    );
  }
}
process.exit(0);
