import { generateKeyPairSync } from "node:crypto";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fakeBrokerToken, jwkThumbprint } from "../../../packages/dispatch/e2e/fake-broker-token";

const [directory, project] = process.argv.slice(2);
if (!directory || !project) throw new Error("name the scratch directory and project");

for (const [kind, scope] of [
  ["runtime", "legion-runtime"],
  ["daemon", "legion-status"],
] as const) {
  const { privateKey, publicKey } = generateKeyPairSync("ec", { namedCurve: "prime256v1" });
  const jkt = await jwkThumbprint(publicKey.export({ format: "jwk" }));
  const access_token = fakeBrokerToken({
    active: true,
    client_id: "dispatch-token-exchange",
    exp: Math.floor(Date.now() / 1000) + 3600,
    ...(kind === "runtime"
      ? { service: "system:serviceaccount:e2e:runtime" }
      : { person: "fake-broker-operator@example.com" }),
    session: `legion-${kind}:${project}`,
    project_scope: "named",
    projects: [project],
    scope,
    jkt,
  });
  const dpop_key = privateKey.export({ format: "pem", type: "pkcs8" });
  await writeFile(
    join(directory, `architect-a2-${kind}-credential`),
    JSON.stringify({ access_token, dpop_key }),
    {
      mode: 0o600,
      flag: "wx",
    }
  );
}
