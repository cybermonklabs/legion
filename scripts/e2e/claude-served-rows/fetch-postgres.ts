#!/usr/bin/env bun
// Fetches PostgreSQL 16's server and pgbouncer, as the PGDG packages of this Debian or Ubuntu
// release, into a directory, with no root: each .deb is unpacked with dpkg-deb -x. A dependency the
// system has not installed is fetched too, from the PGDG archive or from the release's own, one level
// deep. Prints each package and version it unpacked, one per line. The release's own index is
// xz-compressed, which xz decompresses.
//
//   bun scripts/e2e/claude-served-rows/fetch-postgres.ts <dir>
import { mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { basename, dirname, join } from "node:path";

const PGDG = "https://apt.postgresql.org/pub/repos/apt";
const ARCHIVES = new Map<string, [string, string[]]>([
  ["debian", ["https://deb.debian.org/debian", ["main"]]],
  ["ubuntu", ["http://archive.ubuntu.com/ubuntu", ["main", "universe"]]],
]);
const WANTED = ["postgresql-16", "pgbouncer"];
// str.splitlines()'s line boundaries.
// biome-ignore lint/suspicious/noControlCharactersInRegex: splitlines() also breaks at \x1c-\x1e.
const LINE_BREAK = /\r\n|[\n\v\f\r\x1c-\x1e\x85\u2028\u2029]/;

type Stanza = Map<string, string>;

class HttpError extends Error {}

function fail(message: string): never {
  console.error(message);
  process.exit(1);
}

function field(fields: Stanza, key: string): string {
  const value = fields.get(key);
  if (value === undefined) throw new Error(`the stanza of ${fields.get("Package")} has no ${key}`);
  return value;
}

/** value in quotes, its quote, backslashes and unprintable characters escaped, so the refusal of a
 * release shows an empty or odd os-release field as it is. */
function repr(value: string): string {
  const quote = value.includes("'") && !value.includes('"') ? '"' : "'";
  let out = quote;
  for (const ch of value) {
    if (ch === quote || ch === "\\") out += `\\${ch}`;
    else if (ch === "\t") out += "\\t";
    else if (ch === "\n") out += "\\n";
    else if (ch === "\r") out += "\\r";
    else if (ch === " " || !/[\p{C}\p{Z}]/u.test(ch)) out += ch;
    else {
      const code = ch.codePointAt(0) ?? 0;
      const [prefix, width] =
        code <= 0xff
          ? (["x", 2] as const)
          : code <= 0xffff
            ? (["u", 4] as const)
            : (["U", 8] as const);
      out += `\\${prefix}${code.toString(16).padStart(width, "0")}`;
    }
  }
  return out + quote;
}

/** The body at url. seconds bounds each wait for the server, not the whole download, so a slow
 *  transfer that keeps arriving completes; with no seconds nothing bounds it. */
async function download(url: string, seconds?: number): Promise<Uint8Array<ArrayBuffer>> {
  const abort = new AbortController();
  let timer: Timer | undefined;
  const arm = () => {
    clearTimeout(timer);
    if (seconds !== undefined) {
      timer = setTimeout(() => abort.abort(new Error(`${url}: timed out`)), seconds * 1000);
    }
  };
  arm();
  try {
    const response = await fetch(url, { signal: abort.signal });
    if (!response.ok) throw new HttpError(`HTTP Error ${response.status}: ${response.statusText}`);
    const chunks: Uint8Array[] = [];
    for await (const chunk of response.body ?? []) {
      chunks.push(chunk);
      arm();
    }
    return new Uint8Array(Bun.concatArrayBuffers(chunks));
  } finally {
    clearTimeout(timer);
  }
}

function release(): [string, string] {
  const fields = new Map<string, string>();
  for (const line of readFileSync("/etc/os-release", "utf8").split(LINE_BREAK)) {
    const equals = line.indexOf("=");
    if (equals >= 0) fields.set(line.slice(0, equals), line.slice(equals + 1));
  }
  const distro = (fields.get("ID") ?? "").replace(/^"+|"+$/g, "");
  const codename = (fields.get("VERSION_CODENAME") ?? "").replace(/^"+|"+$/g, "");
  if (!ARCHIVES.has(distro) || !codename) {
    fail(
      `fetch-postgres: /etc/os-release names ${repr(distro)} ${repr(codename)}, not a Debian or Ubuntu release`
    );
  }
  return [distro, codename];
}

function newer(a: string, b: string): boolean {
  return (
    Bun.spawnSync(["dpkg", "--compare-versions", a, "gt", b], {
      stdin: "inherit",
      stdout: "inherit",
      stderr: "inherit",
    }).exitCode === 0
  );
}

/** The Packages index at url: each package's newest stanza, by name. */
async function index(url: string): Promise<Map<string, Stanza>> {
  let data: Uint8Array<ArrayBuffer>;
  try {
    data = await download(url, 60);
  } catch (error) {
    if (error instanceof HttpError) fail(`fetch-postgres: ${url}: ${error.message}`);
    throw error;
  }
  let raw: Uint8Array;
  if (url.endsWith(".gz")) {
    raw = Bun.gunzipSync(data);
  } else {
    const xz = Bun.spawnSync(["xz", "--decompress", "--stdout"], { stdin: data, stderr: "pipe" });
    if (xz.exitCode !== 0) {
      throw new Error(`xz could not decompress ${url}: ${xz.stderr.toString()}`);
    }
    raw = xz.stdout;
  }
  const text = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true }).decode(raw);
  const packages = new Map<string, Stanza>();
  for (const stanza of text.split("\n\n")) {
    const fields: Stanza = new Map();
    let key = "";
    for (const line of stanza.split(LINE_BREAK)) {
      if (line.startsWith(" ") && key) {
        fields.set(key, `${fields.get(key)}\n${line}`);
      } else if (line.includes(":")) {
        const colon = line.indexOf(":");
        key = line.slice(0, colon);
        fields.set(key, line.slice(colon + 1).trim());
      }
    }
    const name = fields.get("Package");
    const kept = name === undefined ? undefined : packages.get(name);
    if (name && (kept === undefined || newer(field(fields, "Version"), field(kept, "Version")))) {
      packages.set(name, fields);
    }
  }
  return packages;
}

function installed(name: string): boolean {
  // biome-ignore lint/suspicious/noTemplateCurlyInString: dpkg-query's own format syntax.
  const answer = Bun.spawnSync(["dpkg-query", "-W", "-f=${db:Status-Status}", name], {
    stdout: "pipe",
    stderr: "pipe",
  });
  return answer.exitCode === 0 && answer.stdout.toString() === "installed";
}

async function unpack(base: string, fields: Stanza, out: string): Promise<void> {
  const filename = field(fields, "Filename");
  const deb = join(out, "debs", basename(filename));
  mkdirSync(dirname(deb), { recursive: true });
  writeFileSync(deb, await download(`${base}/${filename}`));
  const dpkg = Bun.spawnSync(["dpkg-deb", "-x", deb, join(out, "root")], {
    stdin: "inherit",
    stdout: "inherit",
    stderr: "inherit",
  });
  if (dpkg.exitCode !== 0) throw new Error(`dpkg-deb -x ${deb} exited ${dpkg.exitCode}`);
  console.log(`${field(fields, "Package")} ${field(fields, "Version")}`);
}

if (process.argv.length !== 3) fail("usage: fetch-postgres.ts <dir>");
const out = process.argv[2];
const [distro, codename] = release();
const pgdg = await index(`${PGDG}/dists/${codename}-pgdg/main/binary-amd64/Packages.gz`);
const [archive, components] = ARCHIVES.get(distro) as [string, string[]];
const own = new Map<string, Stanza>();
for (const component of components) {
  const packages = await index(
    `${archive}/dists/${codename}/${component}/binary-amd64/Packages.xz`
  );
  for (const [name, fields] of packages) own.set(name, fields);
}
const done = new Set<string>();
for (const name of WANTED) {
  const fields = pgdg.get(name);
  if (fields === undefined) throw new Error(`the PGDG index has no ${name}`);
  await unpack(PGDG, fields, out);
  done.add(name);
  for (const alternatives of (fields.get("Depends") ?? "").split(",")) {
    const dependency = alternatives.split("|")[0].split("(")[0].split(":")[0].trim();
    if (!dependency || done.has(dependency) || installed(dependency)) continue;
    done.add(dependency);
    const pgdgFields = pgdg.get(dependency);
    const ownFields = own.get(dependency);
    if (pgdgFields !== undefined) await unpack(PGDG, pgdgFields, out);
    else if (ownFields !== undefined) await unpack(archive, ownFields, out);
  }
}
