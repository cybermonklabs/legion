import assert from "node:assert/strict";
import { createPublicKey, generateKeyPairSync, randomUUID } from "node:crypto";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { StringCodec } from "nats";
import { fakeBrokerToken, jwkThumbprint } from "../../../packages/dispatch/e2e/fake-broker-token";
import type { Rig } from "./host-records-host";
import type { PiAccess, PiAccessPhase } from "./host-records-pi-follows";
import type { Relay } from "./host-records-relay-wire";
import { type Json, record } from "./host-records-runtime";

export function scopedAccess(rig: Rig, relay: Relay): PiAccess {
  return async (session) => {
    assert(rig.accessBroker, "The isolated listener has no scoped broker fixture");
    const suffix = randomUUID().replaceAll("-", "").slice(0, 6).toUpperCase();
    const common = `HC${suffix}`;
    const directory = join(rig.work, "access", session);
    mkdirSync(directory, { recursive: true, mode: 0o700 });
    const phase = async (name: string, projects: readonly string[]): Promise<PiAccessPhase> => {
      const path = join(directory, name);
      mkdirSync(path, { mode: 0o700 });
      const { privateKey } = generateKeyPairSync("ec", { namedCurve: "P-256" });
      const { crv, kty, x, y } = createPublicKey(privateKey).export({ format: "jwk" });
      const jkt = await jwkThumbprint({ crv, kty, x, y });
      const expires = Date.now() + 24 * 60 * 60 * 1000;
      const token = fakeBrokerToken({
        active: true,
        session,
        person: "host-records@example.test",
        project_scope: "person",
        projects,
        client_id: "dispatch-token-exchange",
        jkt,
        exp: Math.floor(expires / 1000),
        valid_for: 8,
      });
      writeFileSync(join(path, "key.pem"), privateKey.export({ type: "pkcs8", format: "pem" }), {
        mode: 0o600,
      });
      const tokenFile = join(path, "token.json");
      writeFileSync(
        tokenFile,
        JSON.stringify({
          access_token: token,
          token_type: "DPoP",
          expires_at: new Date(expires).toISOString(),
          session,
        }),
        { mode: 0o600 }
      );
      const answer = await fetch(`${rig.accessBroker}/v1/oauth/introspect`, {
        method: "POST",
        headers: { "content-type": "application/x-www-form-urlencoded" },
        body: new URLSearchParams({ token }),
        signal: AbortSignal.timeout(10_000),
      });
      assert(answer.ok, `The isolated broker refused introspection: HTTP ${answer.status}`);
      const issued = (await answer.json()) as Json;
      assert.equal(issued.active, true);
      assert.deepEqual(issued.projects, projects);
      record(join(directory, "credentials.jsonl"), {
        at: Date.now(),
        phase: name,
        session,
        projects,
        tokenFile,
        keyFile: join(path, "key.pem"),
      });
      return {
        listener: rig.listener,
        projects,
        environment: {
          AGENT_SECRETS_MACHINE_IDENTITY: "token-file",
          AGENT_SECRETS_SESSION: session,
          AGENT_SECRETS_KEY_DIR: path,
          CIPHER_TOKEN_FILE: tokenFile,
        },
      };
    };
    const before = await phase("before", [common, `HB${suffix}`].sort());
    const after = await phase("after", [common, `HA${suffix}`].sort());
    const codec = StringCodec();
    const registrations = await relay.connection
      .jetstream()
      .views.kv("envoy_sessions", { bindOnly: true });
    return {
      before,
      after,
      ownTopic: `notifications.dispatch.issue.${common}.${common}-1.>`,
      roleTopic: `notifications.dispatch.issue.${common}.${common}-2.>`,
      async recordedProjects(id) {
        const entry = await registrations.get(id);
        assert(entry?.operation === "PUT", `The listener recorded no registration of ${id}`);
        const stored = JSON.parse(codec.decode(entry.value)) as Json;
        assert.equal(stored.session_id, id);
        assert.equal(
          stored.broker_token,
          true,
          "The listener registered without the broker credential"
        );
        assert(
          Array.isArray(stored.projects) &&
            stored.projects.every((project: unknown) => typeof project === "string"),
          "The listener recorded no project list"
        );
        record(join(directory, "registrations.jsonl"), {
          at: Date.now(),
          session: id,
          revision: entry.revision,
          projects: stored.projects,
          brokerToken: stored.broker_token,
        });
        return stored.projects as string[];
      },
    };
  };
}
