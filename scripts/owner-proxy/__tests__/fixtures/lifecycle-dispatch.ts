import { writeFileSync } from "node:fs";
import { join } from "node:path";

export function writeLifecycleDispatchFixture(directory: string, otherCommands = "") {
  writeFileSync(
    join(directory, "dispatch"),
    `#!${process.execPath}
import { appendFileSync, readFileSync } from "node:fs";
import { join } from "node:path";
const [command, flag, target] = process.argv.slice(2);
const issue = process.env.OWNER_PROXY_DOWNTIME_ISSUE;
const events = join(import.meta.dir, "lifecycle-events.jsonl");
if (command === "api" && flag === "--path" && target.startsWith("/api/v1/issues/" + issue + "/events?")) {
  if (process.env.DISPATCH_TOKEN_BROKER !== "1") process.exit(2);
  const rows = readFileSync(events, "utf8").trim().split("\\n").filter(Boolean);
  const query = new URLSearchParams(target.split("?")[1]);
  const before = Number(query.get("before") ?? rows.length + 1);
  const limit = Number(query.get("limit"));
  console.log(JSON.stringify(rows.map((row, i) => ({ ...JSON.parse(row), seq: i + 1 }))
    .filter(event => event.seq < before).reverse().slice(0, limit)));
} else if (command === "comment" && flag === "--issue" && target === issue) {
  if (process.env.DISPATCH_TOKEN_BROKER !== "1") process.exit(2);
  const body = await Bun.stdin.text();
  appendFileSync(events, JSON.stringify({
    type: "comment.created", issue_key: issue,
    actor: { kind: "session", id: process.env.OMP_SESSION_ID, proven: true },
    payload: { body },
  }) + "\\n");
} else {
  ${otherCommands || "await Bun.stdin.text();"}
}
`,
    { mode: 0o700 }
  );
  writeFileSync(join(directory, "lifecycle-events.jsonl"), "");
}
