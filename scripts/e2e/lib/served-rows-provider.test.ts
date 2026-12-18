// The Messages stand-in records the text of each answer it streams, its length in bytes and its
// sha256, apart from the stream's envelope, whose message id counts the run's requests: two runs
// are sent the same answer bytes where those records agree.
import { afterAll, expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Provider } from "./served-rows-provider";
import { field } from "./served-rows-stack";

const directory = mkdtempSync(join(tmpdir(), "served-rows-provider-"));
const provider = new Provider(join(directory, "provider.jsonl"));
provider.start();

afterAll(() => {
  provider.stop();
  rmSync(directory, { recursive: true, force: true });
});

test("the stand-in records the length and sha256 of the text it streams", async () => {
  const run = "SRF-0123456789";
  provider.plan(run, { kind: "large", bytes: 200_000 });
  const answer = await fetch(`${provider.url}/v1/messages`, {
    method: "POST",
    body: JSON.stringify({
      stream: true,
      tools: [{ name: "Bash" }],
      messages: [{ role: "user", content: `8 MiB plain row F: reply with ${run}.` }],
    }),
  });
  let text = "";
  for (const line of (await answer.text()).split("\n")) {
    if (!line.startsWith("data: ")) continue;
    const event: unknown = JSON.parse(line.slice("data: ".length));
    if (field(event, "type") === "content_block_delta")
      text += String(field(field(event, "delta"), "text") ?? "");
  }
  const [request] = provider.carrying(run);
  expect(text).toStartWith(`OK ${run} x`);
  expect(text.length).toBe(200_000);
  expect(request?.textBytes).toBe(Buffer.byteLength(text));
  expect(request?.textSha256).toBe(new Bun.CryptoHasher("sha256").update(text).digest("hex"));
});
