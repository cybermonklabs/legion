import { expect, test } from "bun:test";
import { z } from "zod";
import { ROLE_OPERATIONS, roleToolFields } from "./legion-role-ops";

test("a role's fields tell it of no operation that only another role has", () => {
  const every = Object.values(ROLE_OPERATIONS).flat();
  for (const role of ["architect", "phase-worker", "controller"] as const) {
    const others = every.filter((operation) => !ROLE_OPERATIONS[role].includes(operation));
    const text = JSON.stringify(z.toJSONSchema(z.object(roleToolFields(z, [role]))));
    const told = others.filter((operation) => new RegExp(`\\b${operation}\\b`).test(text));
    expect(told, role).toEqual([]);
  }
});
