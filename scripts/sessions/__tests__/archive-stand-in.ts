import { mkdir, writeFile } from "node:fs/promises";
import { createServer, type Socket } from "node:net";
import { dirname, join } from "node:path";
import type { Server } from "bun";

const sha256 = (bytes: Uint8Array): string =>
  new Bun.CryptoHasher("sha256").update(bytes).digest("hex");

interface CopiedRow {
  readonly key: string;
  readonly object: string;
  readonly content: string;
  readonly part: string;
  readonly mtimeMs: number;
  readonly byteLen: number;
}

interface Copy {
  readonly database: string;
  readonly sessionId: string;
  readonly row: CopiedRow;
  readonly finishedAtUs: number;
  readonly generation: number;
}

export class StandInArchive {
  readonly objects = new Map<string, Map<number, Uint8Array>>();

  constructor(readonly root: string) {}

  async put(
    name: string,
    body: Uint8Array,
    generation: number,
    metadata: Record<string, string>
  ): Promise<void> {
    const generations = this.objects.get(name) ?? new Map<number, Uint8Array>();
    generations.set(generation, body);
    this.objects.set(name, generations);
    for (const [where, bytes] of [
      [join(this.root, ...name.split("/")), body],
      [
        join(this.root, ".meta", ...`${name}.json`.split("/")),
        Buffer.from(JSON.stringify({ generation, metadata })),
      ],
    ] as const) {
      await mkdir(dirname(where), { recursive: true });
      await writeFile(where, bytes);
    }
  }

  async copy({ database, sessionId, row, finishedAtUs, generation }: Copy): Promise<void> {
    const own = Buffer.from(row.content);
    const part = Buffer.from(row.part);
    const data = Buffer.concat([own, part]);
    await this.put(row.object, data, generation, {
      database,
      key: row.key,
      kind: "transcript",
      mtime_ms: String(row.mtimeMs),
      sha256: sha256(data),
    });
    const entry = {
      key: row.key,
      kind: "transcript",
      mtime_ms: row.mtimeMs,
      byte_len: row.byteLen,
      title: null,
      title_source: null,
      title_updated_at: null,
      size: data.length,
      sha256: sha256(data),
      content_len: own.length,
      content_sha256: sha256(own),
      parts: part.length === 0 ? 0 : 1,
      parts_digest: sha256(
        Buffer.from(part.length === 0 ? "" : `${own.length} ${part.length} ${sha256(part)}\n`)
      ),
      part_starts: part.length === 0 ? [] : [own.length],
      object: row.object,
      generation,
    };
    const version = sha256(Buffer.from(JSON.stringify([row.key, row.mtimeMs, row.byteLen])));
    const content = sha256(Buffer.from(JSON.stringify(entry)));
    const manifest = {
      version: 1,
      database,
      session_id: sessionId,
      stem: row.key.slice(0, -".jsonl".length),
      main: row.key,
      max_mtime_ms: row.mtimeMs,
      group_version: version.slice(0, 16),
      content_version: content.slice(0, 16),
      copied_at_ms: 0,
      finished_at_us: finishedAtUs,
      run: "stand-in",
      rows: [entry],
      refs: [],
      blobs: [],
    };
    await this.put(
      `manifests/${database}/${sessionId}/${row.mtimeMs}-${version.slice(0, 16)}-${content.slice(0, 16)}.json`,
      Buffer.from(JSON.stringify(manifest, null, 1)),
      1,
      { database, session_id: sessionId }
    );
  }
}

export const BUCKET = "example-session-archive";
const BUCKET_TOKEN = "example-access-token";
const TOKEN_PATH = "/computeMetadata/v1/instance/service-accounts/default/token";

export interface Requested {
  readonly bucket: string;
  readonly object: string;
  readonly query: URLSearchParams;
}

export interface BucketStandIn {
  readonly port: number;
  readonly requests: readonly Requested[];
  stop(): Promise<void>;
}

export function serveBucket(archive: StandInArchive): BucketStandIn {
  const requests: Requested[] = [];
  const server: Server<undefined> = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    async fetch(request: Request): Promise<Response> {
      const url = new URL(request.url);
      if (url.pathname === TOKEN_PATH) {
        requests.push({ bucket: "", object: "", query: url.searchParams });
        return request.headers.get("Metadata-Flavor") === "Google"
          ? Response.json({ access_token: BUCKET_TOKEN, expires_in: 3600, token_type: "Bearer" })
          : new Response("no metadata flavor", { status: 403 });
      }
      const [, bucket = "", rest = ""] =
        /^\/storage\/v1\/b\/([^/]+)\/o(.*)$/.exec(url.pathname) ?? [];
      const name = rest === "" ? "" : decodeURIComponent(rest.slice(1));
      requests.push({ bucket, object: name, query: url.searchParams });
      if (request.headers.get("Authorization") !== `Bearer ${BUCKET_TOKEN}`) {
        return new Response("no access token", { status: 401 });
      }
      if (bucket === "") return new Response("no such path", { status: 404 });
      if (rest === "") {
        const prefix = url.searchParams.get("prefix") ?? "";
        const names = [...archive.objects.keys()].sort().filter((name) => name.startsWith(prefix));
        const from = Number(url.searchParams.get("pageToken") ?? "0");
        const page = names.slice(from, from + 1);
        return Response.json({
          ...(page.length === 0 ? {} : { items: page.map((name) => ({ name })) }),
          ...(from + page.length < names.length ? { nextPageToken: `${from + page.length}` } : {}),
        });
      }
      const generations = archive.objects.get(name);
      const named = url.searchParams.get("generation");
      const manifest = name.startsWith("manifests/");
      const generation =
        named === null && manifest ? Math.max(...(generations?.keys() ?? [])) : Number(named);
      const body = generations?.get(generation);
      if (body === undefined) return new Response("no such object or generation", { status: 404 });
      return new Response(new Blob([body.slice()]));
    },
  });
  return {
    port: server.port ?? 0,
    requests,
    stop: async () => {
      await server.stop(true);
    },
  };
}

export interface ProxyCanary {
  readonly url: string;
  connections(): number;
  stop(): Promise<void>;
}

export async function proxyCanary(): Promise<ProxyCanary> {
  let count = 0;
  const sockets = new Set<Socket>();
  const server = createServer((socket) => {
    count += 1;
    sockets.add(socket);
    socket.on("error", () => undefined);
    socket.on("close", () => sockets.delete(socket));
    socket.destroy();
  });
  const listening = Promise.withResolvers<void>();
  server.listen(0, "127.0.0.1", listening.resolve);
  await listening.promise;
  const address = server.address();
  const port = typeof address === "object" && address !== null ? address.port : 0;
  return {
    url: `http://127.0.0.1:${port}`,
    connections: () => count,
    stop: async () => {
      for (const socket of sockets) socket.destroy();
      const closed = Promise.withResolvers<void>();
      server.close(() => closed.resolve());
      await closed.promise;
    },
  };
}
