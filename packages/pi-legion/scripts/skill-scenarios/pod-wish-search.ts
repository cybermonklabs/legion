import { mkdir, open, readFile, writeFile } from "node:fs/promises";
import path from "node:path";
import { z } from "zod";
import { openArchive } from "../../../../scripts/sessions/archive";
import { outRefusal, parseInstant } from "./production-dispatch";
import { readOnlyLines } from "./rebuild";
import { SessionEntry, stringsOf } from "./transcript";

const Stores = z
  .array(
    z.strictObject({
      database: z.string().regex(/^[a-z0-9_]+$/),
      serviceFile: z.string().min(1),
      passFile: z.string().min(1),
      archive: z.string().startsWith("gs://"),
    })
  )
  .nonempty();
const RootPath =
  /\/--legion-workspaces-(?:cybermonklabs|sjawhar)-legion-[^/]+--\/[^/]+_[0-9a-f-]{36}\.jsonl$/i;
const PATH_SQL = `SELECT to_json(path) FROM public.omp_session_files
WHERE path ~* :'root_path' ORDER BY path;`;
const PIECES_SQL = `SELECT replace(encode(convert_to(content,'UTF8'),'base64'), E'\\n','')
FROM (
  SELECT -1 AS position, content FROM public.omp_session_files WHERE path = :'session_path'
  UNION ALL
  SELECT start_offset, content FROM public.omp_session_files_parts WHERE path = :'session_path'
) AS piece ORDER BY position;`;

async function* entries(pieces: AsyncIterable<string> | Iterable<string>) {
  let rest = "";
  for await (const piece of pieces) {
    let start = 0;
    for (let end = piece.indexOf("\n"); end >= 0; end = piece.indexOf("\n", start)) {
      const line = rest + piece.slice(start, end);
      if (line.trim()) yield SessionEntry.parse(JSON.parse(line));
      rest = "";
      start = end + 1;
    }
    rest += piece.slice(start);
  }
  if (rest.trim()) yield SessionEntry.parse(JSON.parse(rest));
}

async function* liveParts(file: string, env: Record<string, string | undefined>) {
  for await (const line of readOnlyLines(PIECES_SQL, [`session_path=${file}`], env))
    yield Buffer.from(line, "base64").toString("utf8");
}

const MEMORY = [
  ["memory-guard", /memory guard.{0,100}(?:stopp?ed|ended|kill|terminat)/is],
  ["exit-137", /(?:exit(?:ed)?(?: code| status)?[=:\s]+|status[=:\s]+)137\b/i],
  ["container-oom", /OOMKilled|(?:container|pod).{0,90}(?:killed for memory|out.of.memory)/is],
  [
    "declared-or-measured",
    /(?:need|require|use|measur|peak).{0,90}\d+(?:\.\d+)?\s*(?:GiB|GB|MiB|MB)\b/is,
  ],
  ["assistant-line", /^\s*SEPARATE-POD [A-Z][A-Z0-9]+-\d+ \S+ \S/m],
  ["fits", /(?:fits|fit|headroom|to spare|within).{0,60}(?:GiB|MiB|memory limit|pod)/is],
] as const;

async function* candidates(
  file: string,
  source: "store" | "archive",
  database: string,
  pieces: AsyncIterable<string> | Iterable<string>,
  cut: bigint
) {
  let session: string | undefined;
  let turn: string | undefined;
  let read = 0;
  for await (const entry of entries(pieces)) {
    read++;
    const { timestamp, id, type, customType } = entry;
    if (type === "session" && typeof id === "string") session = id;
    if (timestamp === undefined || typeof id !== "string") continue;
    const time = parseInstant(timestamp);
    if (time === undefined) throw new Error("the transcript has an invalid timestamp");
    if (time > cut) continue;
    const role = entry.message?.role;
    if (role === "user" || role === "developer" || customType === "envoy-message") turn = timestamp;
    const text = stringsOf(entry).join("\n");
    const detail = entry.message?.details;
    const exit =
      role === "toolResult" &&
      typeof detail === "object" &&
      detail !== null &&
      "exitCode" in detail &&
      detail.exitCode === 137;
    const signals = MEMORY.filter(([name, pattern]) => {
      if (name === "assistant-line" && role !== "assistant") return false;
      return pattern.test(text) || (name === "exit-137" && exit);
    }).map(([name]) => name);
    if (signals.length === 0) continue;
    yield { source, database, file, session, turn, entry: id, at: timestamp, role, signals };
  }
  if (read === 0 || session === undefined) throw new Error("no root transcript or session header");
}

const DISPATCH_QUERIES = [
  '"memory guard"',
  '"OOMKilled"',
  '"SEPARATE-POD"',
  '"exit code 137"',
  '"needs more memory"',
  '"fits in the pod"',
];

async function search(storesFile: string, cutText: string, out: string) {
  if (!process.env.LEGION_ISSUE || !process.env.KUBERNETES_SERVICE_HOST)
    throw new Error("search production stores from an authorized Legion issue pod");
  const refusal = outRefusal(out);
  if (refusal !== undefined) throw new Error(refusal);
  const stores = Stores.parse(JSON.parse(await readFile(storesFile, "utf8")));
  const cut = parseInstant(z.iso.datetime().parse(cutText));
  if (cut === undefined) throw new Error("the population's cut is not an RFC 3339 instant");
  await mkdir(out, { mode: 0o700 });
  const results = await open(path.join(out, "transcript-candidates.jsonl"), "wx", 0o600);
  const observations: unknown[] = [];
  try {
    for (const { database, serviceFile, passFile, archive } of stores) {
      const beganAt = new Date().toISOString();
      const env = { PATH: process.env.PATH, PGSERVICEFILE: serviceFile, PGPASSFILE: passFile };
      let connected: string | undefined;
      for await (const line of readOnlyLines("SELECT current_database();", [], env))
        connected = line;
      if (connected !== database)
        throw new Error(`read-only service did not connect to ${database}`);
      let found = 0;
      let unreadable = 0;
      const live = new Set<string>();
      const scan = async (
        file: string,
        source: "store" | "archive",
        pieces: AsyncIterable<string> | Iterable<string>
      ) => {
        try {
          for await (const candidate of candidates(file, source, database, pieces, cut)) {
            await results.write(`${JSON.stringify(candidate)}\n`);
            found++;
          }
        } catch {
          unreadable++;
          await results.write(`${JSON.stringify({ unreadable: true, database, source, file })}\n`);
        }
      };
      for await (const item of readOnlyLines(PATH_SQL, [`root_path=${RootPath.source}`], env)) {
        const file = z.string().parse(JSON.parse(item));
        live.add(file);
        await scan(file, "store", liveParts(file, env));
      }
      // The archive verifies the object's digest and generation before returning its text.
      const archived = openArchive(archive, database, 120_000);
      let older = 0;
      for (const row of await archived.rows(0)) {
        if (live.has(row.key) || !RootPath.test(row.key)) continue;
        older++;
        await scan(
          row.key,
          "archive",
          (async function* () {
            yield await archived.text(row);
          })()
        );
      }
      observations.push({
        database,
        beganAt,
        endedAt: new Date().toISOString(),
        archive,
        live: live.size,
        archived: older,
        found,
        unreadable,
      });
    }
  } finally {
    await results.close();
  }
  const dispatch = [];
  for (const [index, query] of DISPATCH_QUERIES.entries()) {
    let offset = 0;
    for (;;) {
      const beganAt = new Date().toISOString();
      const cmd = [
        "dispatch",
        "search",
        "--query",
        query,
        "--as-of",
        cutText,
        "--limit",
        "50",
        "--offset",
        String(offset),
      ];
      const proc = Bun.spawn(cmd, { stdout: "pipe", stderr: "pipe" });
      const [text, errors, status] = await Promise.all([
        new Response(proc.stdout).text(),
        new Response(proc.stderr).text(),
        proc.exited,
      ]);
      const file = `dispatch-${index + 1}-${offset}.txt`;
      await writeFile(path.join(out, file), `${text}${errors}`, { mode: 0o600, flag: "wx" });
      dispatch.push({ cmd, file, beganAt, endedAt: new Date().toISOString(), status });
      const next = /^Next page: offset (\d+)\.$/m.exec(text)?.[1];
      if (status !== 0 || next === undefined) break;
      if (Number(next) <= offset) throw new Error("the Dispatch search pagination did not advance");
      offset = Number(next);
    }
  }
  await writeFile(
    path.join(out, "search.json"),
    JSON.stringify(
      {
        cut: cutText,
        pathQuery: PATH_SQL,
        rootPath: RootPath.source,
        partsQuery: PIECES_SQL,
        signals: MEMORY.map(([name, regex]) => ({
          name,
          pattern: regex.source,
          flags: regex.flags,
        })),
        observations,
        dispatch,
      },
      null,
      2
    ),
    { mode: 0o600, flag: "wx" }
  );
}

if (import.meta.main) {
  const [stores, cut, out, ...rest] = Bun.argv.slice(2);
  try {
    if (!stores || !cut || !out || rest.length)
      throw new Error("usage: pod-wish-search.ts <stores.json> <cut> <new-private-directory>");
    await search(stores, cut, out);
  } catch (error) {
    console.error(`pod-wish-search: ${error instanceof Error ? error.message : "search failed"}`);
    process.exitCode = 1;
  }
}
