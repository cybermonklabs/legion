import { isDeepStrictEqual } from "node:util";
import { asObject } from "./json.ts";
import { timestampMicros } from "./timestamp.ts";

interface RequestIdentity {
  kind: string;
  item?: string;
  revision?: unknown;
  arrived?: string | null;
  revision_arrived?: string;
  request_seq?: unknown;
}

export interface RequestBinding {
  kind: string;
  item: string;
  project: string;
  revision: unknown;
  arrived: string | null;
  request_seq?: number;
}

type PacketRequest = RequestBinding & Pick<RequestIdentity, "revision_arrived">;

function requestArrival(request: Pick<RequestIdentity, "arrived" | "revision_arrived">) {
  return request.revision_arrived ?? request.arrived;
}

function sameArrival(expected: string | null | undefined, actual: unknown): boolean {
  if (expected == null) return expected === actual;
  const instant = timestampMicros(expected);
  return instant !== undefined && typeof actual === "string" && instant === timestampMicros(actual);
}

export function sameRequestInstance(a: RequestIdentity, b: RequestIdentity): boolean {
  if (a.kind !== b.kind || a.item !== b.item || !isDeepStrictEqual(a.revision, b.revision)) {
    return false;
  }
  if (a.kind !== "approvals" && a.kind !== "questions") return true;
  if (a.request_seq !== b.request_seq) return false;
  const aArrival = requestArrival(a);
  const bArrival = requestArrival(b);
  if (
    a.kind === "questions" &&
    typeof a.revision === "number" &&
    a.request_seq === undefined &&
    (aArrival === undefined || bArrival === undefined)
  ) {
    return true;
  }
  return sameArrival(aArrival, bArrival);
}

export function requestBinding({
  kind,
  item,
  project,
  revision,
  arrived,
  revision_arrived,
  request_seq,
}: PacketRequest): RequestBinding {
  return {
    kind,
    item,
    project,
    revision,
    arrived: revision_arrived ?? arrived,
    ...(request_seq === undefined ? {} : { request_seq }),
  };
}

export function matchesPacketBinding(expected: PacketRequest, value: unknown): boolean {
  const actual = asObject(value);
  return (
    actual !== null &&
    actual.kind === expected.kind &&
    actual.item === expected.item &&
    actual.project === expected.project &&
    isDeepStrictEqual(actual.revision, expected.revision) &&
    sameArrival(requestArrival(expected), actual.arrived) &&
    actual.request_seq === expected.request_seq
  );
}
