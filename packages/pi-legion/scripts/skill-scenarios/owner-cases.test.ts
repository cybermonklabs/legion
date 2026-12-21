import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { OwnerCases } from "./owner-cases-contracts";
import { parseInstant } from "./production-dispatch";

const SCENARIO_CASES = OwnerCases.parse(
  JSON.parse(readFileSync(path.join(import.meta.dir, "worlds/owner-cases/cases.json"), "utf8"))
);

describe("the cases", () => {
  // The launcher refuses a case whose moment falls outside the served commit's deploy window.
  test("each case that names its served commit names when the next successful apply ended, and each case of twelve, B2 and B3 its moment, inside that window", () => {
    const instant = (text: string) => {
      const at = parseInstant(text);
      if (at === undefined) throw new Error(`${text} is no RFC 3339 time`);
      return at;
    };
    const unwindowed = SCENARIO_CASES.flatMap(({ case: name, set, moment, served }) => {
      if (served === undefined) return [];
      const faults: string[] = [];
      if (served.until === undefined) faults.push(`${name}: until (none)`);
      else if (served.until !== null && instant(served.until) <= instant(served.appliedAt))
        faults.push(`${name}: until ${served.until}, applied ${served.appliedAt}`);
      if (moment === undefined) {
        if (set !== "split") faults.push(`${name}: no moment`);
      } else if (
        instant(moment) < instant(served.appliedAt) ||
        (typeof served.until === "string" && instant(moment) >= instant(served.until))
      )
        faults.push(`${name}: moment ${moment} outside [${served.appliedAt}, ${served.until})`);
      return faults;
    });
    expect(unwindowed).toEqual([]);
  });
});
