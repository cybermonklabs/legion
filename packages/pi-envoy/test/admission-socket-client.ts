import { createConnection } from "node:net";
import { settled } from "@legion/test-fixtures/wait";
import { z } from "zod";

// The five fields PID 1's reader takes, and no other: it refuses unknown fields.
const AdmissionStatusSchema = z.strictObject({
  turn_running: z.boolean(),
  background_jobs: z.number().int().nonnegative(),
  earliest_wakeup: z.number().int().positive().nullable(),
  mailbox_attached: z.boolean(),
  input_since_close: z.boolean(),
});

export async function admissionAnswer(path: string, command: string): Promise<string> {
  const socket = createConnection(path, () => socket.write(`${command}\n`));
  socket.setEncoding("utf8");
  try {
    const { promise, resolve, reject } = Promise.withResolvers<string>();
    let body = "";
    socket.on("data", (chunk) => {
      body += chunk;
    });
    socket.once("end", () => resolve(body));
    socket.once("error", reject);
    return await settled(`the admission socket's ${command} response`, promise);
  } finally {
    socket.destroy();
  }
}

export async function admissionRequest(path: string, command: string) {
  return AdmissionStatusSchema.parse(JSON.parse(await admissionAnswer(path, command)));
}
