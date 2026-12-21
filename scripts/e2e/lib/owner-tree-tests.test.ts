import { describe, expect, test } from "bun:test";
import {
  changeFirstStatus,
  convertFirstLoneCR,
  itemProblems,
  type ListItem,
  type ListTest,
  testOutcome,
  testProblems,
} from "./owner-tree-tests";

const entry: ListTest = {
  case: "the outside-merge refusal's merge commit id",
  package: "internal/dispatch/mergebot",
  test: "TestMergeBotJournalsEachRefusalsKindAndTimes",
  run: "^TestMergeBotJournalsEachRefusalsKindAndTimes$/^merged_outside_the_landing,_over_that_refusal_stored_raw_",
  path: ["packages/envoy/internal/dispatch/mergebot/"],
};

const ran = [
  "=== RUN   TestMergeBotJournalsEachRefusalsKindAndTimes",
  "=== RUN   TestMergeBotJournalsEachRefusalsKindAndTimes/merged_outside_the_landing,_over_that_refusal_stored_raw_with_its_kind",
  "    --- FAIL: TestMergeBotJournalsEachRefusalsKindAndTimes/merged_outside_the_landing,_over_that_refusal_stored_raw_with_its_kind (0.51s)",
  "--- FAIL: TestMergeBotJournalsEachRefusalsKindAndTimes (0.52s)",
  "FAIL",
  "FAIL\tgithub.com/sjawhar/envoy/internal/dispatch/mergebot\t3.1s",
].join("\n");

describe("a pinned test's run", () => {
  test("that ran its subtests and left dumps fails the step only where it must pass", () => {
    const outcome = testOutcome(ran, entry.test);
    expect(outcome).toEqual({ built: true, ran: true, passed: false, skipped: [], subtests: 1 });
    expect(testProblems("B's tree", entry, outcome, 2, false)).toEqual([]);
    expect(testProblems("H's tree", entry, outcome, 2, true)).toEqual([
      `${entry.test} (${entry.case}, ${entry.package}) on H's tree failed`,
    ]);
  });

  test("of a test the tree lacks fails naming it", () => {
    const log =
      "testing: warning: no tests to run\nPASS\nok  \tgithub.com/sjawhar/envoy/internal/dispatch/mergebot\t0.2s [no tests to run]\n";
    expect(
      testProblems("the rehearsal tree", entry, testOutcome(log, entry.test), 0, false)
    ).toEqual([
      `${entry.test} (${entry.case}, ${entry.package}) on the rehearsal tree did not run: the tree holds no test of that name`,
    ]);
  });

  test("of a test whose name another test's begins with does not count as that test's", () => {
    const log = ran.replaceAll(
      "TestMergeBotJournalsEachRefusalsKindAndTimes",
      "TestMergeBotJournalsEachRefusalsKindAndTimesTakenOut"
    );
    expect(testOutcome(log, entry.test).ran).toBe(false);
  });

  test("whose package does not build fails naming the test", () => {
    const log =
      "# github.com/sjawhar/envoy/internal/dispatch/mergebot [github.com/sjawhar/envoy/internal/dispatch/mergebot.test]\n./journal_refusals_test.go:12:3: undefined: mergebot.RefusedMergedOutside\nFAIL\tgithub.com/sjawhar/envoy/internal/dispatch/mergebot [build failed]\nFAIL\n";
    expect(testProblems("B's tree", entry, testOutcome(log, entry.test), 0, false)).toEqual([
      `${entry.test} (${entry.case}, ${entry.package}) on B's tree did not build`,
    ]);
  });

  test("that skips, runs no subtest of its selector or leaves no dump fails naming each", () => {
    const log =
      "=== RUN   TestMergeBotJournalsEachRefusalsKindAndTimes\n    x_test.go:9: no database\n--- SKIP: TestMergeBotJournalsEachRefusalsKindAndTimes (0.00s)\n--- PASS: TestMergeBotJournalsEachRefusalsKindAndTimes (0.00s)\n";
    const problems = testProblems("B's tree", entry, testOutcome(log, entry.test), 0, false);
    expect(problems).toHaveLength(3);
    expect(problems[0]).toContain(
      "skipped: --- SKIP: TestMergeBotJournalsEachRefusalsKindAndTimes"
    );
    expect(problems[1]).toContain("ran no subtest its selector");
    expect(problems[2]).toContain("left no dump");
  });
});

describe("a case of the list's items", () => {
  const items: ListItem[] = [
    {
      item: "the outside-merge refusal's merge commit id",
      package: entry.package,
      test: entry.test,
      subtests: "^merged_outside_the_landing,",
    },
    { item: "another case", package: entry.package, test: entry.test, subtests: "^merged_inside$" },
    { item: "a case of another test", package: entry.package, test: "TestOther", subtests: "^x$" },
  ];

  test("whose subtests ended in the run passes, and one none of whose subtests ended fails naming it", () => {
    expect(itemProblems("B's tree", items, entry, ran)).toEqual([
      `the case "another case" ran no subtest of ${entry.test} matching ^merged_inside$ on B's tree`,
    ]);
  });
});

describe("the dump control's changes", () => {
  test("write the first lone CR of a dump as a line feed, past CRLF pairs and a backslash and an r", () => {
    const dump = String.raw`{"rows":[{"a":"x\r\ny","b":"lit \\r here","c":"one\rtwo\rthree"}]}`;
    expect(convertFirstLoneCR(dump)).toBe(
      String.raw`{"rows":[{"a":"x\r\ny","b":"lit \\r here","c":"one\ntwo\rthree"}]}`
    );
    expect(convertFirstLoneCR(String.raw`{"a":"x\r\ny","b":"\\r"}`)).toBeUndefined();
  });

  test("give the first answer status of a requests dump another status", () => {
    expect(changeFirstStatus(`[{"server":1,"method":"GET","status":200},{"status":404}]`)).toBe(
      `[{"server":1,"method":"GET","status":299},{"status":404}]`
    );
    expect(changeFirstStatus(`[{"server":1,"call":"Merge"}]`)).toBeUndefined();
  });
});
