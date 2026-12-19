#!/usr/bin/env bun
/**
 * kv-watch.ts — every write the listener's key-value bucket took, as it happens, for
 * `scripts/smoke-role-takeover.sh`.
 *
 * A bucket the listener writes keeps one value for each key, so a value it wrote and then wrote
 * over or deleted is gone from the bucket. A row that must see such a value — the hand-back mark
 * on a role claim, which the role claim reaper deletes one live window later — reads it here:
 * this process opens a watch of the whole bucket before the row acts and writes each entry the
 * watch delivers to `--out` as one JSON line, at once:
 *
 *   {"at":1761,"stored":1760,"subject":"$KV.envoy_roles.<key>","revision":7,"op":"PUT","record":{...}}
 *
 * The watch reads the bucket's stream, so it delivers only writes the stream stored, in the order
 * it stored them, each with its revision and `stored`, the server's clock in milliseconds when it
 * stored the entry: a compare-and-set the bucket refused (a wrong last revision) is never
 * delivered, though a plain subscription to `$KV.<bucket>.>` sees it. `op` is the entry's
 * operation (`PUT`, `DEL` or `PURGE`), and `record` its value parsed as JSON, `null` where it is
 * empty or not JSON. It asks for updates only, so it delivers what is stored after it opened; it
 * prints `kv-watch ready` once the watch is open, and runs until it is stopped.
 *
 * Usage: bun kv-watch.ts --nats <url> --bucket <name> --out <file>
 */
import { appendFileSync } from "node:fs";
import { connect, KvWatchInclude } from "nats";

function option(name: string): string {
  const at = process.argv.indexOf(`--${name}`);
  const value = at === -1 ? undefined : process.argv[at + 1];
  if (value === undefined) throw new Error(`kv-watch: --${name} is required`);
  return value;
}

const servers = option("nats");
const bucket = option("bucket");
const out = option("out");
const decoder = new TextDecoder();

const connection = await connect({ servers });
const kv = await connection.jetstream().views.kv(bucket, { bindOnly: true });
const entries = await kv.watch({ key: ">", include: KvWatchInclude.UpdatesOnly });
process.stdout.write("kv-watch ready\n");
for await (const entry of entries) {
  const text = decoder.decode(entry.value);
  let record: unknown = null;
  try {
    record = text === "" ? null : (JSON.parse(text) as unknown);
  } catch {
    record = null;
  }
  appendFileSync(
    out,
    `${JSON.stringify({
      at: Date.now(),
      stored: entry.created.getTime(),
      subject: `$KV.${bucket}.${entry.key}`,
      revision: entry.revision,
      op: entry.operation,
      record,
    })}\n`
  );
}
