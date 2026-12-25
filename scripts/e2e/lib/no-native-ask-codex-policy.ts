import { appendFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { type Fields, fields } from "./live-conversation-runtime";
import { waitFor } from "./no-native-ask-codex-runtime";
import { requireCase } from "./no-native-ask-common";

export function cloudPolicy(directory: string, managed: string, env: Record<string, string>) {
  const key = join(directory, "policy-key.pem");
  const cert = join(directory, "policy-cert.pem");
  const created = Bun.spawnSync(
    [
      "openssl",
      "req",
      "-x509",
      "-newkey",
      "rsa:2048",
      "-nodes",
      "-days",
      "1",
      "-subj",
      "/CN=127.0.0.1",
      "-addext",
      "subjectAltName=IP:127.0.0.1",
      "-keyout",
      key,
      "-out",
      cert,
    ],
    { env, timeout: 10_000 }
  );
  requireCase(
    created.exitCode === 0,
    `Could not create the local policy certificate: ${created.stderr.toString()}`
  );
  let active = false;
  let served = 0;
  let refreshed = false;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    tls: { key: Bun.file(key), cert: Bun.file(cert) },
    fetch(request) {
      if (request.method !== "GET" || new URL(request.url).pathname !== "/codex/config/bundle")
        return new Response(null, { status: 404 });
      const fragments = active
        ? [
            {
              id: "message-tool",
              name: "Native ask verification",
              contents: "[features]\nsend_message_to_user_async = true\n",
            },
          ]
        : [];
      served++;
      refreshed ||= active;
      const document = {
        config_toml: { enterprise_managed: [] },
        requirements_toml: { enterprise_managed: fragments },
      };
      appendFileSync(
        join(directory, "cloud-policy.jsonl"),
        `${JSON.stringify({ served, active, document })}\n`
      );
      return Response.json(document);
    },
  });
  env.CODEX_CA_CERTIFICATE = cert;
  writeFileSync(
    join(managed, "requirements.toml"),
    `[config_server]\nbase_url = ${JSON.stringify(server.url.origin)}\n`
  );
  return {
    async publish(read: () => Promise<Fields>) {
      requireCase(served > 0, "Codex did not fetch the initial cloud configuration");
      const timeout = 16 * 60_000;
      active = true;
      await waitFor(
        "Codex's pinned background configuration refresh",
        async () => refreshed || undefined,
        timeout
      );
      await waitFor(
        "the refreshed managed feature requirement",
        async () => {
          const packet = await read();
          const requirements = fields(fields(packet.result).requirements);
          return (
            fields(requirements.featureRequirements).send_message_to_user_async === true ||
            undefined
          );
        },
        15_000
      );
    },
    close: async () => {
      await server.stop(true);
      await Promise.all([Bun.file(key).delete(), Bun.file(cert).delete()]);
    },
  };
}
