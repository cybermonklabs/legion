import { expect, test } from "bun:test";
import { fixtureServices } from "./fixture-services";

const core = "nats://127.0.0.1:14222";
const dedicated = {
  LEGION_TEST_SKILL_SCENARIOS_SERVICES: "declared",
  SKILL_SCENARIOS_POSTGRES_URL: "postgres://postgres:ci@127.0.0.1:15432/postgres",
  SKILL_SCENARIOS_NATS_URL: "nats://127.0.0.1:24222",
};

test("the dedicated pair wins together and leaves the OMP core coordinates unchanged", () => {
  const env = {
    ...dedicated,
    LEGION_TEST_PG_DSN: "",
    LEGION_TEST_NATS_URL: core,
    LEGION_TEST_NATS_MONITOR_URL: "http://127.0.0.1:18222",
  };
  const before = { ...env };
  expect(fixtureServices(env)).toEqual({
    postgres: dedicated.SKILL_SCENARIOS_POSTGRES_URL,
    nats: dedicated.SKILL_SCENARIOS_NATS_URL,
  });
  expect(env).toEqual(before);
  expect(fixtureServices({ ...env, LEGION_TEST_PG_DSN: "postgres://legacy/postgres" })).toEqual({
    postgres: dedicated.SKILL_SCENARIOS_POSTGRES_URL,
    nats: dedicated.SKILL_SCENARIOS_NATS_URL,
  });
});

test("an incomplete dedicated pair refuses before legacy selection or Docker fallback", () => {
  for (const postgres of [undefined, "", dedicated.SKILL_SCENARIOS_POSTGRES_URL]) {
    for (const nats of [undefined, "", dedicated.SKILL_SCENARIOS_NATS_URL]) {
      if ((postgres === undefined && nats === undefined) || (postgres && nats)) continue;
      expect(() =>
        fixtureServices({
          SKILL_SCENARIOS_POSTGRES_URL: postgres,
          SKILL_SCENARIOS_NATS_URL: nats,
          LEGION_TEST_SKILL_SCENARIOS_SERVICES: "declared",
          LEGION_TEST_PG_DSN: "postgres://legacy/postgres",
          LEGION_TEST_NATS_URL: core,
        })
      ).toThrow("must both be nonempty");
    }
  }
});

test("declared fixtures refuse two missing inputs instead of using a legacy server", () => {
  expect(() =>
    fixtureServices({
      LEGION_TEST_SKILL_SCENARIOS_SERVICES: "declared",
      LEGION_TEST_PG_DSN: "postgres://legacy/postgres",
      LEGION_TEST_NATS_URL: core,
    })
  ).toThrow("must both be nonempty");
});

test("native developer fixtures keep legacy selection outside the declared target", () => {
  for (const extra of [
    {},
    dedicated,
    { SKILL_SCENARIOS_POSTGRES_URL: dedicated.SKILL_SCENARIOS_POSTGRES_URL },
    { SKILL_SCENARIOS_POSTGRES_URL: "", SKILL_SCENARIOS_NATS_URL: "" },
  ]) {
    expect(
      fixtureServices({
        ...extra,
        LEGION_TEST_SKILL_SCENARIOS_SERVICES: undefined,
        LEGION_TEST_PG_DSN: "postgres://legacy/postgres",
        LEGION_TEST_NATS_URL: core,
      })
    ).toEqual({ postgres: "postgres://legacy/postgres", nats: core });
  }
});

test("a scrubbed or absent legacy PostgreSQL URL is not a supplied server", () => {
  for (const postgres of [undefined, ""]) {
    expect(
      fixtureServices({ LEGION_TEST_PG_DSN: postgres, LEGION_TEST_NATS_URL: core })
    ).toBeUndefined();
  }
  expect(fixtureServices({ LEGION_TEST_PG_DSN: "postgres://legacy/postgres" })).toBeUndefined();
});
