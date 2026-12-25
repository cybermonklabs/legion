import { expect, test } from "bun:test";
import { registerRetryBudgetMs } from "./register-retry-budget";

const setting = "LEGION_REGISTER_RETRY_BUDGET_MS";

test.each([
  [undefined, 20_000],
  ["", 20_000],
  ["2000", 2_000],
  ["1", 1],
  ["20000", 20_000],
] as const)(
  "register budget setting %j gives a budget of %d ms without warning",
  (value, budget) => {
    const warnings: string[] = [];
    expect(
      registerRetryBudgetMs({ [setting]: value }, { warn: (message) => warnings.push(message) })
    ).toBe(budget);
    expect(warnings).toEqual([]);
  }
);

test.each([" ", "soon", "1.5", "-1", "0", "+5", "1e3", "0x10", "20001", "60000"])(
  "invalid register budget setting %j keeps the default budget and warns",
  (value) => {
    const warnings: string[] = [];
    expect(
      registerRetryBudgetMs({ [setting]: value }, { warn: (message) => warnings.push(message) })
    ).toBe(20_000);
    expect(warnings).toHaveLength(1);
    expect(warnings[0]).toContain(setting);
  }
);
