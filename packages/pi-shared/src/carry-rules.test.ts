import { describe, expect, test } from "bun:test";
import {
  type CarryRuleDeclaration,
  declareCarryRules,
  entryPayload,
  withPayload,
} from "./carry-rules";
import type { CarryRule, CarryRuleOptions, CarryRuleSpec, PiApi } from "./pi-types";

const DECLARATIONS: readonly CarryRuleDeclaration[] = [
  { name: "example-state", spec: { rule: "newest-on-path" } },
  { name: "example-ledger", spec: { rule: "all", maxAgeMs: 60_000 } },
];

describe("declareCarryRules", () => {
  test("declares each rule on the host, in order, as the host's own method call", () => {
    const declared: [string, CarryRule | CarryRuleSpec, CarryRuleOptions | undefined][] = [];
    const host = {
      registerCarryRule(
        name: string,
        rule: CarryRule | CarryRuleSpec,
        options?: CarryRuleOptions
      ): void {
        // Oh My Pi's API object reaches its runtime through `this`.
        expect(this).toBe(host);
        declared.push([name, rule, options]);
      },
    } satisfies Pick<PiApi, "registerCarryRule">;

    declareCarryRules(host, DECLARATIONS);

    expect(declared).toEqual([
      ["example-state", { rule: "newest-on-path" }, undefined],
      ["example-ledger", { rule: "all", maxAgeMs: 60_000 }, undefined],
    ]);
  });

  test("leaves a host without registerCarryRule as it is", () => {
    const host: Pick<PiApi, "registerCarryRule"> = {};

    expect(() => declareCarryRules(host, DECLARATIONS)).not.toThrow();
    expect(host).toEqual({});
  });
});

describe("entryPayload and withPayload", () => {
  test("read a custom entry's data and a custom message's details, and frame a fold's result", () => {
    const custom = { type: "custom", customType: "state", id: "a", data: { at: 1 } };
    const message = {
      type: "custom_message",
      customType: "card",
      id: "b",
      content: "text",
      details: { event_id: "e" },
    };

    expect(entryPayload(custom)).toEqual({ at: 1 });
    expect(entryPayload(message)).toEqual({ event_id: "e" });
    expect(entryPayload({ type: "custom", data: [1] })).toBeUndefined();
    expect(entryPayload({ type: "message", details: { at: 1 } })).toBeUndefined();
    expect(withPayload(custom, { folded: true })).toEqual({ ...custom, data: { folded: true } });
    expect(withPayload(message, { folded: true })).toEqual({
      ...message,
      content: "",
      details: { folded: true },
    });
  });
});
