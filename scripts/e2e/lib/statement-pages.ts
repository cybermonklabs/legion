import { connect, createServer, type Socket } from "node:net";

const database = new URL(process.env.DATABASE_URL as string);
const port = Number(database.searchParams.get("port") ?? (database.port || 5432));
const noticeType = "N".charCodeAt(0);

function pagesOf(notice: Buffer) {
  const fields = notice.toString("utf8").split("\0");
  const text = fields.find((field) => field.startsWith("M"))?.slice(1) ?? "";
  const [, plan] = text.split(" plan:\n");
  if (!text.startsWith("duration: ") || plan === undefined) return undefined;
  const root = JSON.parse(plan);
  return {
    pages:
      root.Plan["Shared Hit Blocks"] +
      root.Plan["Shared Read Blocks"] +
      root.Plan["Temp Read Blocks"] +
      root.Plan["Temp Written Blocks"],
    id: Bun.hash(root["Query Text"]).toString(36),
    query: root["Query Text"].replace(/\s+/g, " ").slice(0, 200),
  };
}

function report(upstream: Socket) {
  let held = Buffer.alloc(0);
  let skip = 0;
  upstream.on("data", (chunk: Buffer) => {
    const skipped = Math.min(skip, chunk.length);
    skip -= skipped;
    held = Buffer.concat([held, chunk.subarray(skipped)]);
    let at = 0;
    while (held.length - at >= 5) {
      const end = at + 1 + held.readInt32BE(at + 1);
      const isNotice = held[at] === noticeType;
      if (isNotice && end > held.length) break;
      const read = isNotice ? pagesOf(held.subarray(at + 5, end)) : undefined;
      if (read) console.log(JSON.stringify(read));
      skip = Math.max(0, end - held.length);
      at = Math.min(end, held.length);
    }
    held = held.subarray(at);
  });
}

const relay = createServer((client) => {
  const upstream = connect(port, process.env.DATABASE_HOST as string);
  report(upstream);
  client.pipe(upstream).pipe(client);
  client.on("error", () => upstream.destroy());
  upstream.on("error", () => client.destroy());
});
relay.listen(0, "127.0.0.1", () => {
  const address = relay.address();
  if (typeof address === "object")
    console.log(`statement pages relay on 127.0.0.1:${address?.port}`);
});
