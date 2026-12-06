import { expect, test } from "bun:test";
import { rebuiltRoles, roleProfile } from "./role-profile";

for (const selected of [undefined, "legacy", "rebuilt"] as const) {
  test(`role profile ${selected ?? "omitted"} resolves without an ambient cache`, () => {
    const env: NodeJS.ProcessEnv = selected === undefined ? {} : { LEGION_ROLE_PROFILE: selected };
    expect(roleProfile(env)).toBe(selected ?? "legacy");
    expect(rebuiltRoles(env)).toBe(selected === "rebuilt");
    env.LEGION_ROLE_PROFILE = "rebuilt";
    expect(rebuiltRoles(env)).toBe(true);
    env.LEGION_ROLE_PROFILE = "legacy";
    expect(rebuiltRoles(env)).toBe(false);
  });
}

test("an invalid launch profile is refused", () => {
  expect(() => roleProfile({ LEGION_ROLE_PROFILE: "other" })).toThrow("legacy or rebuilt");
});
