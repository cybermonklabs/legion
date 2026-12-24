export function controllerP0Services(
  postgres: string | undefined,
  nats: string | undefined,
  jetStream: boolean
): {
  SKILL_SCENARIOS_POSTGRES_URL: string | undefined;
  SKILL_SCENARIOS_NATS_URL: string | undefined;
} {
  const given = jetStream && Boolean(postgres && nats);
  return {
    SKILL_SCENARIOS_POSTGRES_URL: given ? postgres : undefined,
    SKILL_SCENARIOS_NATS_URL: given ? nats : undefined,
  };
}
