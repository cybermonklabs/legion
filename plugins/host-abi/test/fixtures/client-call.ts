import { HostAbiClient, HostAbiError } from "../../src/client";
import type { HostAbiClientOptions } from "../../src/client";

const socketPath = process.env["HOST_ABI_SOCKET"];
const session = process.env["HOST_ABI_SESSION"];
const method = process.env["HOST_ABI_METHOD"] ?? "ping";
const majorStr = process.env["HOST_ABI_MAJOR"];

if (!socketPath || session === undefined) {
  process.stdout.write(
    JSON.stringify({
      ok: false,
      error: "HOST_ABI_SOCKET and HOST_ABI_SESSION are required",
    }),
  );
  process.exit(1);
}

const opts: HostAbiClientOptions = {
  socketPath,
  ...(majorStr !== undefined ? { major: Number(majorStr) } : {}),
};

const client = new HostAbiClient(opts);

try {
  const result = await client.call(method, session, undefined);
  process.stdout.write(JSON.stringify({ ok: true, result }));
} catch (error) {
  if (error instanceof HostAbiError) {
    process.stdout.write(
      JSON.stringify({ ok: false, error: error.message, code: error.code }),
    );
  } else {
    const e = error instanceof Error ? error : new Error(String(error));
    process.stdout.write(JSON.stringify({ ok: false, error: e.message }));
  }
}
