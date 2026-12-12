/** Select one supplied pair without redirecting the core NATS used by the OMP suites. */
export function fixtureServices(
  env: NodeJS.ProcessEnv
): { postgres: string; nats: string } | undefined {
  const postgres = env.SKILL_SCENARIOS_POSTGRES_URL;
  const nats = env.SKILL_SCENARIOS_NATS_URL;
  if (env.LEGION_TEST_SKILL_SCENARIOS_SERVICES === "declared") {
    if (!postgres || !nats) {
      throw new Error(
        "SKILL_SCENARIOS_POSTGRES_URL and SKILL_SCENARIOS_NATS_URL must both be nonempty; refusing to mix servers or provision Docker services"
      );
    }
    return { postgres, nats };
  }
  // Native developer runs can still supply their existing pair or let rig.sh own containers.
  if (env.LEGION_TEST_PG_DSN && env.LEGION_TEST_NATS_URL) {
    return { postgres: env.LEGION_TEST_PG_DSN, nats: env.LEGION_TEST_NATS_URL };
  }
  return undefined;
}
