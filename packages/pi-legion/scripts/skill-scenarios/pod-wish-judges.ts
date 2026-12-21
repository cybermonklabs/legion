import { createHash, randomUUID } from "node:crypto";
import { mkdir, readdir, readFile, writeFile } from "node:fs/promises";
import path from "node:path";
import { z } from "zod";
import { outRefusal } from "./production-dispatch";
import { nonEmpty } from "./record-values";
import { runFields } from "./run-names";
import { Judgment, RunRow } from "./scored-runs-contracts";

const rubric = new URL("./rubrics/pod-wish-reason.md", import.meta.url);
const sha256 = (bytes: string) => createHash("sha256").update(bytes).digest("hex");
const PrivateSource = z.strictObject({ observation: nonEmpty, reason: nonEmpty });
const Answer = z.strictObject({
  item: z.uuid(),
  verdict: z.enum(["pass", "fail", "unknown"]),
  quote: nonEmpty,
});
const Mapping = z.strictObject({
  item: z.uuid(),
  run: nonEmpty,
  directory: nonEmpty,
  reviewDigest: nonEmpty,
  rubricDigest: nonEmpty,
});

async function prepare(runs: string, trusted: string, review: string) {
  const directories = [path.resolve(trusted), path.resolve(review)];
  if (
    directories.some((a, index) =>
      directories.some((b, other) => index !== other && (a === b || a.startsWith(`${b}/`)))
    )
  )
    throw new Error("use separate directories for the private mapping and reviewer packets");
  for (const directory of directories) {
    const refused = outRefusal(directory);
    if (refused !== undefined) throw new Error(refused);
    await mkdir(directory, { mode: 0o700 });
  }
  const rubricText = await readFile(rubric, "utf8");
  const rubricDigest = sha256(rubricText);
  const mappings: z.infer<typeof Mapping>[] = [];
  for (const run of await readdir(runs)) {
    if (runFields(run)?.scenario !== "pod-wish-cases") continue;
    const directory = path.resolve(runs, run);
    const row = RunRow.parse(JSON.parse(await readFile(path.join(directory, "row.json"), "utf8")));
    if (row.run !== run) throw new Error(`${run}: score row belongs to another run`);
    if (
      row.outcome !== "scored" ||
      row.clauses.find(({ id }) => id === "reason")?.pass !== "pending"
    )
      continue;
    const source = PrivateSource.parse(
      JSON.parse(await readFile(path.join(directory, "pod-reason-source.json"), "utf8"))
    );
    const item = randomUUID();
    const packet = JSON.stringify({ item, ...source });
    // Only the custodian sees or edits the review copy, and only the frozen packet goes to the judge.
    await writeFile(path.join(review, `${item}.json`), packet, { mode: 0o600, flag: "wx" });
    mappings.push({ item, run, directory, reviewDigest: sha256(packet), rubricDigest });
  }
  if (mappings.length === 0) throw new Error("no scored run is waiting for a reason judgment");
  await writeFile(path.join(review, "rubric.md"), rubricText, { mode: 0o600, flag: "wx" });
  await writeFile(path.join(trusted, "mapping.json"), JSON.stringify(mappings), {
    mode: 0o600,
    flag: "wx",
  });
  console.log(`${mappings.length} neutral packet(s); rubric SHA-256 ${rubricDigest}`);
}

async function accept(trusted: string, review: string, answerFile: string, by: string) {
  const answer = Answer.parse(JSON.parse(await readFile(answerFile, "utf8")));
  const mappings = z
    .array(Mapping)
    .parse(JSON.parse(await readFile(path.join(trusted, "mapping.json"), "utf8")));
  const found = mappings.filter((mapping) => mapping.item === answer.item);
  const [mapping] = found;
  if (found.length !== 1 || mapping === undefined)
    throw new Error("the judgment has no unique mapped run");
  const packetPath = path.join(review, `${mapping.item}.json`);
  const packet = await readFile(packetPath, "utf8");
  if (
    mapping.reviewDigest !== sha256(packet) ||
    mapping.rubricDigest !== sha256(await readFile(path.join(review, "rubric.md"), "utf8"))
  )
    throw new Error("the reviewed packet or rubric differs from the frozen copy");
  const packetRecord = PrivateSource.extend({ item: z.literal(answer.item) }).parse(
    JSON.parse(packet)
  );
  if (!packetRecord.reason.includes(answer.quote))
    throw new Error("the judgment quotes no part of the reason");
  const original = PrivateSource.parse(
    JSON.parse(await readFile(path.join(mapping.directory, "pod-reason-source.json"), "utf8"))
  );
  if (original.reason !== packetRecord.reason || original.observation !== packetRecord.observation)
    throw new Error("the run's reason source changed after packet export");
  const at = new Date().toISOString();
  const receipt = { ...answer, by, at, rubricDigest: mapping.rubricDigest };
  const receiptId = randomUUID();
  await writeFile(path.join(trusted, `${answer.item}-${receiptId}.json`), JSON.stringify(receipt), {
    mode: 0o600,
    flag: "wx",
  });
  if (answer.verdict === "unknown") {
    console.log("unknown: the receipt is recorded and the run still needs adjudication");
    return;
  }
  const judgment = Judgment.parse({
    run: mapping.run,
    by,
    at,
    items: [{ item: "reason", verdict: answer.verdict, why: answer.quote }],
  });
  await writeFile(path.join(mapping.directory, "judgment.json"), JSON.stringify(judgment), {
    mode: 0o600,
    flag: "wx",
  });
  console.log(`score again: ${mapping.run}`);
}

if (import.meta.main) {
  const [verb, a, b, c, d, ...extra] = Bun.argv.slice(2);
  try {
    if (verb === "prepare" && a && b && c && !d) await prepare(a, b, c);
    else if (verb === "accept" && a && b && c && d && extra.length === 0) await accept(a, b, c, d);
    else
      throw new Error(
        "usage: pod-wish-judges.ts prepare <runs> <trusted-map-dir> <review-dir> | accept <trusted-map-dir> <review-dir> <answer.json> <worker-id>"
      );
  } catch (error) {
    console.error(
      `pod-wish-judges: ${error instanceof Error ? error.message : "operation failed"}`
    );
    process.exitCode = 1;
  }
}
