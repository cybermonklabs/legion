import { describe, expect, test } from "bun:test";
import type { CarryEntry } from "../src/pi-types";
import {
  type CarryRuleCall,
  carriedByRule,
  carryCensusFindings,
  type HostCall,
  recordingHost,
} from "./carry-census";

const call = (name: string, rule: unknown, options?: unknown): CarryRuleCall => ({
  name,
  rule,
  options,
});

describe("carryCensusFindings", () => {
  test("finds nothing when each written name has one rule the host accepts", () => {
    const calls = [
      call("state", "newest-on-path"),
      call("ledger", "all", { maxAgeMs: 1 }),
      call("cursor", {
        rule: "newest",
        accepts: () => true,
        key: () => ["a", "b"],
        untilField: "until",
        limit: 3,
        project: (entry: unknown) => entry,
        fold: (_kept: unknown, entry: unknown) => entry,
      }),
    ];

    expect(carryCensusFindings(calls, ["state", "ledger", "cursor"])).toEqual([]);
  });

  test("names a written name with no rule, one with two, and a rule for a name not written", () => {
    const calls = [call("twice", "none"), call("twice", { rule: "all" }), call("stray", "none")];

    expect(carryCensusFindings(calls, ["missing", "twice"])).toEqual([
      "missing: written with no carry rule",
      "twice: 2 carry rules",
      "stray: a carry rule for a name the plugin does not write",
    ]);
  });

  test("names each rule and field the host refuses", () => {
    const calls = [
      call("rule", "latest"),
      call("spec", { rule: "latest" }),
      call("options", "all", "maxAgeMs"),
      call("unread", "all", { maxAge: 1 }),
      call("unreadSpec", { rule: "all", filter: () => true }),
      call("age", { rule: "all", maxAgeMs: 0 }),
      call("endless", "all", { maxAgeMs: Number.POSITIVE_INFINITY }),
      call("key", { rule: "newest", key: "" }),
      call("until", { rule: "all", untilField: 3 }),
      call("limit", { rule: "all", limit: 1.5 }),
      call("accepts", { rule: "all", accepts: true }),
      call("fold", { rule: "all", fold: () => undefined }),
    ];

    expect(
      carryCensusFindings(
        calls,
        calls.map((each) => each.name)
      )
    ).toEqual([
      "rule: the rule latest is none of the five",
      "spec: the rule latest is none of the five",
      "options: the options are no object",
      "unread: the field maxAge is none the host reads",
      "unreadSpec: the field filter is none the host reads",
      "age: maxAgeMs is no positive finite number",
      "endless: maxAgeMs is no positive finite number",
      "key: key is neither a field name nor a function",
      "until: untilField is no field name",
      "limit: limit is no positive whole number",
      "accepts: accepts is no function",
      "fold: fold takes a newest rule",
    ]);
  });
});

describe("recordingHost", () => {
  test("records each call but registerCarryRule, by what its first argument names", () => {
    const calls: HostCall[] = [];
    const ran: string[] = [];
    const host = recordingHost(
      {
        on: (event: string) => ran.push(event),
        registerTool: (tool: { readonly name: string }) => ran.push(tool.name),
        registerCarryRule: (name: string) => ran.push(name),
        appendEntry: (_customType: string, _data: unknown) => ran.push("appended"),
      },
      calls
    );

    host.on("session_start");
    host.registerTool({ name: "envoy_send" });
    host.registerCarryRule("state");
    host.appendEntry("state", { at: 1 });

    expect(ran).toEqual(["session_start", "envoy_send", "state", "appended"]);
    expect(calls).toEqual([
      { member: "on", names: "session_start" },
      { member: "registerTool", names: "envoy_send" },
      { member: "appendEntry", names: "state" },
    ]);
  });
});

describe("carriedByRule", () => {
  const HOUR = 3_600_000;
  const entry = (id: string, hour: number, data: unknown): CarryEntry => ({
    type: "custom",
    customType: "kind",
    id,
    parentId: null,
    timestamp: new Date(hour * HOUR).toISOString(),
    data,
  });
  const entries = [
    entry("a", 1, { peer: "x", n: 1 }),
    entry("b", 2, { peer: "y", n: 2 }),
    entry("c", 3, { peer: "x", n: 3 }),
    entry("d", 4, { bad: true }),
  ];
  const scope = { sessionId: "s", now: 5 * HOUR };

  test("keeps the newest accepted entry of each key while it is in force", () => {
    const accepts = (each: CarryEntry) =>
      typeof (each.data as { peer?: unknown }).peer === "string";

    expect(
      carriedByRule({ rule: "newest", key: "peer", accepts }, entries, scope).map((e) => e.id)
    ).toEqual(["b", "c"]);
    expect(
      carriedByRule(
        { rule: "newest", key: "peer", accepts, maxAgeMs: 2.5 * HOUR },
        entries,
        scope
      ).map((e) => e.id)
    ).toEqual(["c"]);
    expect(carriedByRule({ rule: "all", limit: 2 }, entries, scope).map((e) => e.id)).toEqual([
      "c",
      "d",
    ]);
    expect(
      carriedByRule({ rule: "newest-on-path" }, entries, {
        ...scope,
        onPath: (e) => e.id !== "d",
      }).map((e) => e.id)
    ).toEqual(["c"]);
  });

  test("folds a key's entries in file order, framed as the newest of them", () => {
    const sum = (kept: CarryEntry | undefined, each: CarryEntry): CarryEntry => ({
      ...each,
      data: {
        n:
          ((kept?.data as { n?: number } | undefined)?.n ?? 0) +
          ((each.data as { n?: number }).n ?? 0),
      },
    });

    // In file order, each framed as its key's newest entry: `y` (b), `x` (c), then `d`, with no
    // `peer`, under the key of an absent field.
    expect(carriedByRule({ rule: "newest", key: "peer", fold: sum }, entries, scope)).toEqual([
      { ...entries[1], data: { n: 2 } },
      { ...entries[2], data: { n: 4 } },
      { ...entries[3], data: { n: 0 } },
    ]);
  });
});
