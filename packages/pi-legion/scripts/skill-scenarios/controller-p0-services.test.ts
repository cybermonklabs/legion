import { expect, test } from "bun:test";
import path from "node:path";
import { scriptFunctions } from "../../../../scripts/e2e/lib/script-functions";
import { controllerP0Services } from "./controller-p0-services";

const givenServices = scriptFunctions(path.join(import.meta.dir, "rig.sh"))("given_services");
const postgres = "postgres://postgres:ci@127.0.0.1:5432/postgres";
const nats = "nats://127.0.0.1:4222";
const isolated = "isolated\n<unset>\n<unset>\n";

// rig.sh's own given_services decides from what the selector hands it: given services are
// reused, and with none the batch starts its own JetStream NATS and Postgres containers.
for (const row of [
  {
    name: "the job's shared core-NATS service is not reused",
    postgres,
    nats,
    jetStream: false,
    want: isolated,
  },
  {
    name: "the pod's own Postgres and JetStream NATS are reused",
    postgres,
    nats,
    jetStream: true,
    want: `given\n${postgres}\n${nats}\n`,
  },
  {
    name: "a Postgres with no NATS is not handed over",
    postgres,
    nats: undefined,
    jetStream: true,
    want: isolated,
  },
  {
    name: "a NATS with no Postgres is not handed over",
    postgres: undefined,
    nats,
    jetStream: true,
    want: isolated,
  },
]) {
  test(`controller-p0 services: ${row.name}`, () => {
    const result = Bun.spawnSync(
      [
        "bash",
        "-c",
        `${givenServices}
if given_services; then printf 'given\\n'; else printf 'isolated\\n'; fi
printf '%s\\n' "\${SKILL_SCENARIOS_POSTGRES_URL-<unset>}" "\${SKILL_SCENARIOS_NATS_URL-<unset>}"`,
      ],
      {
        env: {
          PATH: process.env.PATH,
          ...controllerP0Services(row.postgres, row.nats, row.jetStream),
        },
      }
    );
    expect({
      code: result.exitCode,
      out: result.stdout.toString(),
      err: result.stderr.toString(),
    }).toEqual({ code: 0, out: row.want, err: "" });
  });
}
