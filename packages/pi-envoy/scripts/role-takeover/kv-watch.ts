#!/usr/bin/env bun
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
