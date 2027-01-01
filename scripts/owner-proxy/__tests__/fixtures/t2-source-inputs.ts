import { createHash, randomUUID } from "node:crypto";
import {
  mkdirSync,
  mkdtempSync,
  readFileSync,
  readlinkSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig, type ProxyConfig } from "../../../../skills/owner-proxy/scripts/lib/config.ts";

export async function withReceiptConfig(check: (config: ProxyConfig) => Promise<void>) {
  const directory = mkdtempSync(join(tmpdir(), "owner-proxy-source-input-"));
  const path = join(directory, "owner-proxy.yaml");
  const previousState = process.env.XDG_STATE_HOME;
  process.env.XDG_STATE_HOME = directory;
  try {
    writeFileSync(
      path,
      `owner: {email: owner@example.org, github: owner}
ledger: dispatch://PROBE
report_to: dispatch://PROBE-2
model: fixture
kinds: {approvals: off, questions: shadow, code_owner_reviews: off, deployments: off}
projects: {OTHER: {kinds: {questions: off}}}
`
    );
    await check(loadConfig(path));
  } finally {
    if (previousState === undefined) delete process.env.XDG_STATE_HOME;
    else process.env.XDG_STATE_HOME = previousState;
    rmSync(directory, { recursive: true, force: true });
  }
}

function receiptPath(config: ProxyConfig, id: string) {
  const state = process.env.XDG_STATE_HOME;
  if (!state) throw new Error("The receipt test needs isolated XDG_STATE_HOME");
  const namespace = createHash("sha256")
    .update(
      JSON.stringify([
        config.path,
        "owner@example.org",
        "owner",
        "dispatch://PROBE",
        process.env.DISPATCH_URL ?? "",
        process.env.OWNER_PROXY_SHADOW_DISPATCH_ORIGIN ?? "",
      ])
    )
    .digest("hex");
  const directory = join(state, "legion", "owner-proxy", "source-receipts", namespace);
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  return join(directory, `${id}.json`);
}

export function savedReceipt(
  config: ProxyConfig,
  kind: string,
  at: string,
  items: unknown[],
  wakeAt = at
) {
  const id = randomUUID();
  const path = receiptPath(config, id);
  writeFileSync(
    path,
    JSON.stringify({
      id,
      kind,
      path: "waiting_read",
      wakeAt,
      at,
      startedAt: at,
      result: { ok: true, count: items.length, items },
    }),
    { mode: 0o600 }
  );
  return () => readFileSync(path, "utf8");
}

export function corruptReceipt(config: ProxyConfig, damage: "corrupt" | "unsafe", text: string) {
  const path = receiptPath(config, randomUUID());
  if (damage === "corrupt") {
    writeFileSync(path, text, { mode: 0o600 });
    return () => readFileSync(path, "utf8");
  }
  const target = join(config.path, "..", `${randomUUID()}.json`);
  writeFileSync(target, JSON.stringify({ marker: text }), { mode: 0o600 });
  symlinkSync(target, path);
  return () =>
    readlinkSync(path) === target ? JSON.parse(readFileSync(target, "utf8")).marker : undefined;
}
