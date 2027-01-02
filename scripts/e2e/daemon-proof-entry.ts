import { spawn } from "bun";

const script = process.env.LEGION_E2E_PROOF_SCRIPT;
if (script === undefined || script === "") {
  console.error(
    "daemon-proof-entry: LEGION_E2E_PROOF_SCRIPT names the entry script, and it is not set"
  );
  process.exit(2);
}
const part = process.env.LEGION_E2E_PROOF_PART;
const proof = spawn(["bash", script, ...(part ? [part] : []), ...process.argv.slice(2)], {
  stdin: "inherit",
  stdout: "inherit",
  stderr: "inherit",
});
for (const signal of ["SIGINT", "SIGTERM"] as const) {
  process.on(signal, () => proof.kill(signal));
}
await proof.exited;
process.exit(proof.exitCode ?? 1);
