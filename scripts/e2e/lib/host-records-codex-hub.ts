import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { nkeys } from "@nats-io/nats-core";

const [directory] = process.argv.slice(2);
if (!directory) throw new Error("Usage: host-records-codex-hub.ts DIRECTORY");
mkdirSync(directory, { recursive: true, mode: 0o700 });

const pairs = { service: nkeys.createUser(), issuer: nkeys.createAccount(), xkey: nkeys.createCurve() };
for (const [name, pair] of Object.entries(pairs)) writeFileSync(join(directory, `${name}.seed`), pair.getSeed(), { mode: 0o600 });
const service = pairs.service.getPublicKey();
const local = nkeys.createUser().getPublicKey();

// Clients of this proof that present nothing are the listed local user. A client that presents a
// broker token is no listed user, so the callout service alone decides whether it may connect.
writeFileSync(join(directory, "nats.conf"), `authorization {
  timeout: 2
  users = [
    { nkey: "${service}", permissions: { publish: { allow: ["$SYS._INBOX.>"] }, subscribe: { allow: ["$SYS.REQ.USER.AUTH"] } } }
    { nkey: "${local}" }
  ]
  auth_callout {
    issuer: "${pairs.issuer.getPublicKey()}"
    account: "$G"
    auth_users: ["${service}", "${local}"]
    xkey: "${pairs.xkey.getPublicKey()}"
  }
}
no_auth_user: "${local}"
`, { mode: 0o600 });
