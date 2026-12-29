import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { tag } from "./host-records-claude-handled";
import { DatabaseGate } from "./host-records-database-gate";
import type { Host } from "./host-records-host";
import { type Json, matching, Refusal, record, until } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const LATE_SAVE_MS = 8_000;

/** A directory of the kind node that outlives a pod, as a kept volume does. */
class KeptVolume {
  readonly path = `/host-records-kept/${randomUUID()}`;
  private readonly node: string;
  constructor() {
    const context = process.env.HOST_RECORDS_KUBE_CONTEXT;
    assert(context?.startsWith("kind-"), "The kept volume needs the driver's own kind cluster");
    this.node = `${context.slice("kind-".length)}-control-plane`;
    this.onTheNode(`mkdir -p ${this.path} && chown 1000:1000 ${this.path}`);
  }
  save(): void {
    this.onTheNode(`rm -rf ${this.path}.saved && cp -a ${this.path} ${this.path}.saved`);
  }
  /** Puts the volume back as it was at `save`, in the same directory. */
  putBack(): void {
    this.onTheNode(
      `find ${this.path} -mindepth 1 -delete && cp -a ${this.path}.saved/. ${this.path}/`
    );
  }
  remove(): void {
    this.onTheNode(`rm -rf ${this.path} ${this.path}.saved`);
  }
  /** Whether the copy that `save` made holds `words`. */
  saved(words: string): boolean {
    return this.onTheNode(`grep -rlF -- ${words} ${this.path}.saved || true`).trim() !== "";
  }
  private onTheNode(command: string): string {
    const { status, stderr, stdout } = spawnSync("docker", ["exec", this.node, "sh", "-c", command], {
      encoding: "utf8",
      timeout: 60_000,
    });
    assert.equal(status, 0, `The node refused ${command}: ${stderr}`);
    return stdout;
  }
}

const note: { unasked?: string } = {};

/** Asks the launcher whether the line of `words` is saved, or nothing of a launcher that answers no such question. */
async function receipt(host: Host, words: string): Promise<Json | undefined> {
  const requested = await host
    .socket("keeper", { operation: "capability", sessionId: host.id, requestId: randomUUID() })
    .catch((error: unknown) => {
      note.unasked = String(error);
      return undefined;
    });
  if (requested === undefined) return undefined;
  assert.equal(requested.kind, "ready", `The launcher is not ready: ${requested.reason}`);
  let startByte = 0;
  for (const line of (await host.file("transcript")).split(/(?<=\n)/)) {
    const bytes = Buffer.from(line);
    if (matching(line, host.id, words).length === 1) {
      const binding = { sessionId: host.id, journalId: host.id };
      return host.socket("keeper", {
        sessionId: host.id,
        requestId: randomUUID(),
        rows: [
          {
            binding,
            journal: { journalId: host.id, incarnation: requested.incarnation },
            location: {
              kind: "bytes",
              fileId: requested.transcriptFile,
              startByte,
              endByteExclusive: startByte + bytes.length,
              digest: createHash("sha256").update(bytes).digest("hex"),
            },
          },
        ],
      });
    }
    startByte += bytes.length;
  }
  throw new Refusal("The pod's own file does not hold the line whose receipt is asked for");
}

const SHORTER = `
const fs = require("node:fs");
const [, projects, session] = process.argv;
const path = fs
  .readdirSync(projects)
  .map((name) => projects + "/" + name + "/" + session + ".jsonl")
  .find((each) => fs.existsSync(each));
const lines = fs.readFileSync(path, "utf8").split("\\n");
let at = -1;
for (const [index, line] of lines.entries()) {
  if (line === "") continue;
  if (JSON.parse(line).uuid === undefined && (at < 0 || line.length > lines[at].length)) at = index;
}
if (at < 0) throw new Error("no line without a uuid");
const [gone] = lines.splice(at, 1);
fs.writeFileSync(path, lines.join("\\n"));
process.stdout.write(
  JSON.stringify({
    type: JSON.parse(gone).type,
    bytes: Buffer.byteLength(gone),
    digest: require("node:crypto").createHash("sha256").update(gone).digest("hex"),
  })
);
`;

/**
 * A line that the launcher confirmed as saved comes back when its node goes before the kept volume has it.
 * - `ahead`: the volume was ahead of the saved conversation once.
 * - `rewritten`: the conversation was rewritten shorter once, before the volume's older state.
 * - `before-the-rewrite`: the volume's older state is the one before the conversation was rewritten shorter.
 * - `unsaved-rewrite`: the volume stays, and only its file holds the rewrite and the third line.
 */
export async function keptVolume(
  scenarios: Scenarios,
  unused: Host,
  before: "ahead" | "rewritten" | "before-the-rewrite" | "unsaved-rewrite"
): Promise<void> {
  const { relay } = scenarios;
  const advertised = process.env.HOST_RECORDS_ADVERTISE_HOST;
  assert(advertised, "The kept volume needs an address of this machine for its database route");
  const volume = new KeptVolume();
  const gate = await DatabaseGate.open(
    new URL(readFileSync(scenarios.rig.databaseFile, "utf8").trim())
  );
  const words: string[] = [];
  const counted = (raw: string, session: string): number[] =>
    words.map((each) => matching(raw, session, each).length);
  const taken = async (host: Host, name: string, where: "row" | "file"): Promise<void> => {
    const said = tag(`kept-${name}`);
    words.push(said);
    await relay.publish(host.id, said);
    const delivery = await relay.delivery(host.id, said);
    await until(
      `the ${where} of the conversation to hold ${name}`,
      async () => {
        const raw = where === "row" ? host.stored("transcript") : host.file("transcript");
        return matching(await raw, host.id, said).length === 1 ? true : undefined;
      },
      120_000
    );
    await relay.done(delivery);
    await Bun.sleep(LATE_SAVE_MS);
  };
  const seen = async (host: Host, step: string): Promise<Json> => {
    const row = await host.stored("transcript");
    const file = await host.file("transcript");
    const result = {
      row: counted(row, host.id),
      file: counted(file, host.id),
      emptyLinesInTheRow: row.trimEnd().split("\n").filter((line) => line.trim() === "").length,
      isSame: row === file,
      isFileTheStart: row.startsWith(file),
    };
    record(join(unused.dir, "kept-volume.jsonl"), { step, ...result });
    console.log(`LIST kept-volume ${JSON.stringify({ step, ...result })}`);
    return result;
  };
  const generation = (name: string, earlier?: Host): Host => {
    const host = scenarios.host(join(unused.dir, name), false, earlier?.id, earlier?.run);
    host.generation = earlier?.generation ?? 0;
    host.keptConfig = volume.path;
    return host;
  };
  const saves = async (host: Host): Promise<void> => {
    await taken(host, "c", "row");
    const answer = await receipt(host, words.at(-1)!);
    const kept = { receipt: answer ?? null, unasked: note.unasked };
    record(join(unused.dir, "kept-volume.jsonl"), kept);
    console.log(`LIST kept-volume ${JSON.stringify({ receipt: answer?.kind ?? null })}`);
    if (answer !== undefined)
      assert.equal(answer.kind, "committed", `The launcher did not confirm: ${answer.reason}`);
    const { row } = await seen(host, "confirmed");
    assert.deepEqual(row, [1, 1, 1], "The launcher did not save the conversation");
    await host.capture("confirmed");
    await host.kill(true);
  };
  const digest = (line: string): string => createHash("sha256").update(line).digest("hex");
  const shortened = async (host: Host): Promise<Json> => {
    const path = `${host.root}/config/projects`;
    const gone = JSON.parse(
      await host.kubectlWithin(
        30_000,
        "exec",
        host.pod!,
        "-c",
        "roles",
        "--",
        "node",
        "-e",
        SHORTER,
        path,
        host.id
      )
    );
    record(join(unused.dir, "kept-volume.jsonl"), { step: "rewritten", gone });
    await Bun.sleep(LATE_SAVE_MS);
    await seen(host, "rewritten-shorter");
    return gone;
  };
  let lastFile = async (): Promise<string> => "";
  const oneMore = async (earlier: Host): Promise<void> => {
    const last = generation("last", earlier);
    await last.start(true);
    await seen(last, "at-the-next-start");
    await taken(last, "d", "row");
    const { row, file } = await seen(last, "after-one-more-line");
    lastFile = () => last.file("transcript");
    await last.capture("ended");
    assert.deepEqual(
      { row, file },
      { row: [1, 1, 1, 1], file: [1, 1, 1, 1] },
      before === "unsaved-rewrite"
        ? "A line that only the kept volume held is gone after a start"
        : "A line that was saved is gone after a start on the older volume"
    );
  };
  try {
    let host = generation("first");
    if (before === "unsaved-rewrite") {
      host.sessionDatabase = { host: advertised, port: gate.port };
      await host.start(false);
      await taken(host, "a", "row");
      await taken(host, "b", "row");
      gate.close();
      const gone = await shortened(host);
      await taken(host, "c", "file");
      const { row, file } = await seen(host, "without-its-last-save");
      if (row[2] !== 0 || file[2] !== 1)
        throw new Refusal("The first generation did not end with a line that only its file holds");
      await host.capture("ended");
      await host.kill(true);
      await oneMore(host);
      assert(
        !(await lastFile()).split("\n").some((line) => digest(line) === gone.digest),
        "The row that the rewrite took out is back"
      );
      return;
    }
    if (before === "ahead") {
      host.sessionDatabase = { host: advertised, port: gate.port };
      await host.start(false);
      await taken(host, "a", "row");
      gate.close();
      await taken(host, "b", "file");
      const { row, file } = await seen(host, "without-its-last-save");
      if (row[1] !== 0 || file[1] !== 1)
        throw new Refusal("The first generation did not end with a line that only its file holds");
      await host.capture("ended");
      await host.kill(true);
      volume.save();
      host = generation("second", host);
      await host.start(true);
    } else {
      await host.start(false);
      await taken(host, "a", "row");
      if (before === "rewritten") await shortened(host);
      await taken(host, "b", "row");
      volume.save();
      if (before === "before-the-rewrite") await shortened(host);
    }
    await saves(host);
    if (!volume.saved(words[1]!) || volume.saved(words[2]!))
      throw new Refusal("The copy of the volume lacks the second line, or holds the third");
    volume.putBack();

    await oneMore(host);
  } finally {
    gate.close();
    volume.remove();
  }
}
