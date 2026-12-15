import { mkdir, writeFile } from "node:fs/promises";
import { createServer, type Socket } from "node:net";
import { dirname, join } from "node:path";
import type { Server } from "bun";

/**
 * The session archive as message-wait.test.ts hands it to the script: a directory laid out as the
 * archive job's copy to a directory lays it out, the Cloud Storage JSON API and the metadata
 * server over the same objects, and a proxy that must never be dialled. Every name here is made
 * up, since this repository is public.
 */

const sha256 = (bytes: Uint8Array): string =>
  new Bun.CryptoHasher("sha256").update(bytes).digest("hex");

/** One row of a session group as the archive job copies it: the path the store held it at, the
 *  object its bytes go to, its own content and the one part beside it ("" for none), its last
 *  write and the whole text's length. */
interface CopiedRow {
  readonly key: string;
  readonly object: string;
  readonly content: string;
  readonly part: string;
  readonly mtimeMs: number;
  readonly byteLen: number;
}

/** One copy of a one-row session group: the database and session it is of, the row, when the copy
 *  finished by the store's clock, and the generation its object was written at. */
interface Copy {
  readonly database: string;
  readonly sessionId: string;
  readonly row: CopiedRow;
  readonly finishedAtUs: number;
  readonly generation: number;
}

/**
 * An archive in a directory, and every generation of each object it was handed, by name, which
 * the stand-in bucket serves. A directory keeps one generation of an object, the last one written,
 * as the job's directory copy does; `.meta/<name>.json` holds its generation and metadata.
 */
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

  /**
   * One copy of a session group: the row's bytes, its own content and then its part, at its
   * object, and the group's manifest,
   * `manifests/<database>/<session id>/<newest mtime_ms>-<version>-<content>.json`, which names the
   * row and the object and generation holding its bytes. The two version strings in the
   * manifest's name are digests, which is all that name asks of them: the reader reads the group's
   * newest write from the name and everything else from the manifest's own fields.
   */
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
      // Each part's offset, its length and its SHA-256, a line each, digested.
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

/** The bucket a run names for the archive itself, and the token its metadata server mints. */
export const BUCKET = "example-session-archive";
const BUCKET_TOKEN = "example-access-token";
/** The same objects, the first SLOW_AT_ONCE manifest reads after `resetPeak` held open until that
 *  many are open at once, so the reads a run makes at once pile up however far apart it sends them
 *  within the server's idle limit (Bun.serve's default idleTimeout, 10 s, which ends a held read),
 *  and the most of them at once can be counted (`peak`). */
export const SLOW_BUCKET = "example-slow-archive";
/** Buckets whose listing is malformed: `items` that is no list, and a next page token that is no
 *  string. */
export const BAD_ITEMS_BUCKET = "example-bad-items-archive";
export const BAD_TOKEN_BUCKET = "example-bad-token-archive";
/** A bucket that holds no object: its listing is `{}`, a page with no `items`. */
export const EMPTY_BUCKET = "example-empty-archive";
const TOKEN_PATH = "/computeMetadata/v1/instance/service-accounts/default/token";
/** How many manifest reads the slow bucket holds open before it serves them: the script's bound,
 *  archive.ts's ARCHIVE_READERS. A run whose bound is lower never opens that many, so the server's
 *  10 s idle limit ends its first held read, which fails the run and its test. A run within the
 *  bound sends its first SLOW_AT_ONCE reads at once, well inside that limit. */
const SLOW_AT_ONCE = 16;
/** How long the slow bucket keeps its full hold before it serves it: the window a read past the
 *  bound has to arrive in and be counted (`peak`). A run within the bound sends no such read
 *  however long it is given, so this can only miss a run past the bound, never fail one within it;
 *  no event marks a read that never comes. */
const SLOW_WINDOW_MS = 30;

/** One request the stand-in took: the bucket it named ("" for the token), the object it read
 *  ("" for the token and for a listing), and its query. */
export interface Requested {
  readonly bucket: string;
  readonly object: string;
  readonly query: URLSearchParams;
}

export interface BucketStandIn {
  readonly port: number;
  /** Every request it took, in order. */
  readonly requests: readonly Requested[];
  /** The most manifest reads the slow bucket held open at once since `resetPeak`. */
  peak(): number;
  /** Zero the count, and hold the next SLOW_AT_ONCE manifest reads of the slow bucket. */
  resetPeak(): void;
  stop(): Promise<void>;
}

/**
 * The Cloud Storage JSON API and the metadata server, over `archive`'s objects, so that the read a
 * pod makes — a `gs://` archive, with the token of the account the pod runs as — is a read a test
 * makes too. The script takes both hosts from the environment (`GCE_METADATA_HOST`,
 * `STORAGE_EMULATOR_HOST`). It mints one token and refuses a request that does not carry it; it
 * lists one object per page, so a reader that reads no further page misses objects; and it serves
 * an object that is no manifest only at a generation it holds, so a reader that names none, or the
 * wrong one, reads nothing. A manifest is read with no generation, as every reader reads it.
 */
export function serveBucket(archive: StandInArchive): BucketStandIn {
  const requests: Requested[] = [];
  let open = 0;
  let most = 0;
  /** The releases of the slow bucket's held manifest reads, from `resetPeak` until SLOW_AT_ONCE of
   *  them are held; null while it holds none. */
  let gathering: (() => void)[] | null = null;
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
        if (bucket === BAD_ITEMS_BUCKET) return Response.json({ items: { name: "an object" } });
        if (bucket === BAD_TOKEN_BUCKET) return Response.json({ items: [], nextPageToken: 7 });
        if (bucket === EMPTY_BUCKET) return Response.json({});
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
      if (bucket === SLOW_BUCKET && manifest) {
        open += 1;
        most = Math.max(most, open);
        if (gathering !== null) {
          // Held until the run has SLOW_AT_ONCE reads open: the reads are another process's, and
          // only a read held open lets the next ones arrive while it is.
          const held = gathering;
          const { promise: released, resolve: release } = Promise.withResolvers<void>();
          held.push(release);
          if (held.length === SLOW_AT_ONCE) {
            gathering = null;
            // A real wait, the one span the hold keeps: see SLOW_WINDOW_MS.
            await Bun.sleep(SLOW_WINDOW_MS);
            for (const each of held) each();
          }
          await released;
        }
        open -= 1;
      }
      return new Response(new Blob([body.slice()]));
    },
  });
  return {
    port: server.port ?? 0,
    requests,
    peak: () => most,
    resetPeak: () => {
      most = 0;
      gathering = [];
    },
    stop: async () => {
      await server.stop(true);
    },
  };
}

/** How often the trickling server below sends its next byte. */
const TRICKLE_MS = 10;
const SPACE = new Uint8Array([0x20]);

export interface TrickleServer {
  readonly port: number;
  stop(): Promise<void>;
}

/**
 * A server that answers every request at once with a status and headers, then sends one byte of
 * its body every TRICKLE_MS and never ends it: a connection that is never idle and never done, so
 * only a deadline on the whole exchange ends a request to it.
 */
export function serveTrickle(): TrickleServer {
  const server: Server<undefined> = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch(): Response {
      const body = new ReadableStream<Uint8Array>({
        // A real wait: the reader is another process, which no fake clock reaches.
        async pull(controller) {
          await Bun.sleep(TRICKLE_MS);
          controller.enqueue(SPACE);
        },
      });
      return new Response(body, { headers: { "Content-Type": "application/json" } });
    },
  });
  return {
    port: server.port ?? 0,
    stop: async () => {
      await server.stop(true);
    },
  };
}

export interface ProxyCanary {
  /** The proxy URL a run's proxy variables name. */
  readonly url: string;
  /** How many connections reached it. */
  connections(): number;
  stop(): Promise<void>;
}

/** A proxy that counts each connection made to it and drops it unanswered: a run whose requests
 *  go through no proxy leaves its count at 0. */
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
