#!/usr/bin/env bun
import { appendFileSync } from "node:fs";
import { Kvm, KvWatchInclude } from "@nats-io/kv";
import { connect } from "@nats-io/transport-node";

function option(name: string): string {
  const at = process.argv.indexOf(`--${name}`);
  const value = at === -1 ? undefined : process.argv[at + 1];
  if (value === undefined) throw new Error(`kv-watch: --${name} is required`);
  return value;
}

const servers = option("nats");
const bucket = option("bucket");
const out = option("out");

const connection = await connect({ servers });
const kv = await new Kvm(connection).open(bucket);
const entries = await kv.watch({ key: ">", include: KvWatchInclude.UpdatesOnly });
process.stdout.write("kv-watch ready\n");
for await (const entry of entries) {
  const text = entry.string();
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
