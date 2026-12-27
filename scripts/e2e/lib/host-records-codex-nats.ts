import assert from "node:assert/strict";
import { type AddressInfo, connect, createServer, type Server, type Socket } from "node:net";
import { createInbox, Empty, type NatsConnection, StringCodec } from "nats";
import type { Json } from "./host-records-runtime";

const codec = StringCodec();
const CHUNK_BYTES = 128 * 1024;
const WAIT_MS = 60_000;

export type StreamBackup = { stream: string; config: Json; state: Json; chunks: Uint8Array[] };

/** A loopback way to NATS that can be cut, so a host loses its connection and nothing else. */
export class NatsGate {
  private readonly sockets = new Set<Socket>();
  private isCut = false;
  private constructor(
    private readonly server: Server,
    readonly url: string
  ) {}
  static async open(target: string): Promise<NatsGate> {
    const { hostname, port } = new URL(target);
    const server = createServer();
    const listening = Promise.withResolvers<void>();
    server.once("error", listening.reject);
    server.listen(0, "127.0.0.1", listening.resolve);
    await listening.promise;
    const gate = new NatsGate(server, `nats://127.0.0.1:${(server.address() as AddressInfo).port}`);
    server.on("connection", (near) => {
      if (gate.isCut) {
        near.destroy();
        return;
      }
      const far = connect(Number(port), hostname);
      for (const socket of [near, far]) {
        gate.sockets.add(socket);
        socket.on("error", () => {});
        socket.on("close", () => {
          gate.sockets.delete(socket);
          near.destroy();
          far.destroy();
        });
      }
      near.pipe(far).pipe(near);
    });
    return gate;
  }
  cut(): void {
    this.isCut = true;
    for (const socket of this.sockets) socket.destroy();
  }
  restore(): void {
    this.isCut = false;
  }
  close(): void {
    this.cut();
    this.server.close();
  }
}

async function api(connection: NatsConnection, subject: string, body: Json): Promise<Json> {
  const answer = JSON.parse(
    codec.decode(
      (
        await connection.request(`$JS.API.${subject}`, codec.encode(JSON.stringify(body)), {
          timeout: WAIT_MS,
        })
      ).data
    )
  ) as Json;
  assert(!answer.error, `${subject}: ${JSON.stringify(answer.error)}`);
  return answer;
}

/** Takes the server's own backup of a stream, with each consumer's position. */
export async function backUpStream(
  connection: NatsConnection,
  stream: string
): Promise<StreamBackup> {
  const inbox = createInbox();
  const chunks: Uint8Array[] = [];
  const ended = Promise.withResolvers<void>();
  const subscription = connection.subscribe(inbox, {
    callback(error, message) {
      if (error) {
        ended.reject(error);
        return;
      }
      if (message.data.length === 0) {
        const status = message.headers?.get("Status");
        if (status)
          ended.reject(
            new Error(
              `The backup of ${stream} ended with ${status} ${message.headers?.get("Description") ?? ""}`
            )
          );
        else ended.resolve();
        return;
      }
      chunks.push(message.data.slice());
      if (message.reply) connection.publish(message.reply, Empty);
    },
  });
  const timer = setTimeout(
    () => ended.reject(new Error(`The backup of ${stream} did not end in ${WAIT_MS} ms`)),
    WAIT_MS
  );
  try {
    const answer = await api(connection, `STREAM.SNAPSHOT.${stream}`, {
      deliver_subject: inbox,
      no_consumers: false,
      chunk_size: CHUNK_BYTES,
    });
    await ended.promise;
    return { stream, config: answer.config, state: answer.state, chunks };
  } finally {
    clearTimeout(timer);
    subscription.unsubscribe();
  }
}

/** Puts a backup in place of the stream as it now stands. */
export async function restoreStream(
  connection: NatsConnection,
  backup: StreamBackup
): Promise<Json> {
  await api(connection, `STREAM.DELETE.${backup.stream}`, {});
  const { deliver_subject: target } = await api(connection, `STREAM.RESTORE.${backup.stream}`, {
    config: backup.config,
    state: backup.state,
  });
  for (const chunk of backup.chunks) {
    const answer = codec.decode(
      (await connection.request(target, chunk, { timeout: WAIT_MS })).data
    );
    if (answer !== "")
      assert(!JSON.parse(answer).error, `The restore of ${backup.stream} was refused: ${answer}`);
  }
  const restored = JSON.parse(
    codec.decode((await connection.request(target, Empty, { timeout: WAIT_MS })).data)
  ) as Json;
  assert(
    !restored.error,
    `The restore of ${backup.stream} failed: ${JSON.stringify(restored.error)}`
  );
  return restored;
}
