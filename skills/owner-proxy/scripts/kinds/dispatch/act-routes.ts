import { field, stringField } from "../../lib/json.ts";

type Read = (path: string) => Promise<unknown>;

export async function dispatchActRouteFailure(
  kind: string,
  origin: string,
  get: Read
): Promise<string | undefined> {
  const approval = kind === "approvals";
  const indexes = [
    {
      path: "/api/v1",
      rows: "routes",
      required: [
        "GET /api/v1/asks/{id}",
        "GET /api/v1/events/log",
        ...(approval
          ? ["GET /api/v1/artifacts/{id}", "GET /api/v1/artifacts/{id}/reviews"]
          : ["POST /api/v1/asks/{id}/answer"]),
      ],
    },
    {
      path: "/api/v2",
      rows: "items",
      required: [
        "GET /api/v2/events/{id}",
        ...(approval ? ["POST /api/v2/artifacts/{id}/approval-request-reviews"] : []),
      ],
    },
  ];
  for (const { path, rows, required } of indexes) {
    const index = await get(path).catch(() => undefined);
    const entries = field(index, rows);
    if (
      !Array.isArray(entries) ||
      !entries.length ||
      (rows === "items" &&
        (field(index, "offset") !== 0 || field(index, "total") !== entries.length))
    ) {
      return `Dispatch at ${origin} did not provide a complete route list at GET ${path}.`;
    }
    const served = new Set(
      entries.map((entry) => `${stringField(entry, "method")} ${stringField(entry, "path")}`)
    );
    const missing = required.filter((route) => !served.has(route));
    if (missing.length) return `Dispatch at ${origin} does not serve ${missing.join(", ")}.`;
  }
}
