import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { select, selectedSchedules } from "./host-records-options";

const matrix = process.argv[2];
assert(matrix, "A local matrix path is required");
let count = 0;
for (const line of readFileSync(matrix, "utf8").split("\n")) {
  if (line === "" || line.startsWith("#")) continue;
  const fields = line.split("|");
  assert.equal(fields.length, 7, `Malformed selector row: ${line}`);
  const [name, host, base, version, , cases] = fields as [string, string, string, string, string, string, string];
  for (const item of cases.split(" ").filter(Boolean)) {
    const slash = item.indexOf("/");
    assert(slash > 0 && slash < item.length - 1, `Malformed case ${item}`);
    const args = ["--host", host, "--case", item.slice(0, slash), "--schedule", item.slice(slash + 1),
      ...(base ? ["--base", base] : []), ...(version ? ["--claude-version", version] : []),
      "--evidence-dir", "/not-used-by-selector-validation"];
    const selection = await select(args, "local");
    const schedules = await selectedSchedules(selection);
    assert.equal(schedules.length, 1, `${name}: ${item} selects ${schedules.length} schedules`);
    assert.equal(schedules[0]!.host, host, `${name}: wrong selected host`);
    count++;
  }
}
console.log(`${count} schedules selected from ${matrix}; no host was started`);
