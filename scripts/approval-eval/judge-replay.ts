import { normalizeEvidence, ReplayRead, type ReplayVersion } from "./replay-read";

export function withholdEmbeddedDispatchAsks(
  markdown: string,
  argument: readonly string[]
): string {
  const withheld = argument.map(normalizeEvidence).filter(Boolean);
  return markdown.replace(
    /^(:{3,})(?:ask|decision)(?=[{ \t\r\n])[^\n]*\n[\s\S]*?^\1[ \t]*\r?$/gm,
    (block) => {
      const evidence = normalizeEvidence(block);
      return withheld.some((text) => evidence.includes(text)) ? "" : block;
    }
  );
}

type DatedRead = { operation: string; at: string; value: unknown };
export interface DispatchReplay {
  askedAt: string;
  whoami: unknown;
  reads: DatedRead[];
}

export interface DispatchTrace {
  operation: string;
  servedAt: string;
  versionAt?: string;
  value?: unknown;
  refused?: string;
}

export function makeReplayDispatch(
  data: DispatchReplay,
  log: (row: DispatchTrace) => void = () => {}
) {
  const versions: ReplayVersion[] = data.reads.map(({ operation, at, value }) => ({
    key: operation,
    phase: "facts",
    at,
    text: JSON.stringify(value),
  }));
  const history = new ReplayRead(data.askedAt, versions, { answer: [], argument: [] });
  return (args: string[]): unknown => {
    let operation = args.join(" ");
    let servedAt = data.askedAt;
    try {
      const [command, flag, value, asOf, time] = args;
      if (command === "whoami" && (args.length === 1 || (args.length === 2 && flag === "--json"))) {
        log({ operation, servedAt, versionAt: servedAt, value: data.whoami });
        return data.whoami;
      }
      if (
        command === "api" &&
        flag === "--path" &&
        args.length === 3 &&
        value?.startsWith("/api/v1/")
      ) {
        const url = new URL(value, "https://example.invalid");
        const date = url.searchParams.getAll("as_of");
        const until = url.searchParams.getAll("until");
        const historyRoute = /^\/api\/v1\/me\/(?:answers|reviews)$/.test(url.pathname);
        if (historyRoute && date.length === 0 && until.length === 1 && until[0]) {
          servedAt = until[0];
          url.searchParams.delete("until");
        } else {
          if (date.length !== 1 || !date[0] || until.length > 1)
            throw new Error("A replay API read needs one as_of time");
          servedAt = date[0];
        }
        if (
          until.length &&
          (!Number.isFinite(Date.parse(until[0])) || Date.parse(until[0]) > Date.parse(servedAt))
        ) {
          throw new Error("Read window until is later than as_of or cannot be dated");
        }
        url.searchParams.delete("as_of");
        url.searchParams.sort();
        operation = `${url.pathname}${url.search}`;
      } else if (
        command === "doc-read" &&
        flag === "--ref" &&
        value?.startsWith("dispatch://") &&
        args.length === 5 &&
        asOf === "--as-of" &&
        time
      ) {
        operation = `doc-read ${value}`;
        servedAt = time;
      } else {
        throw new Error("The replay accepts only explicitly dated Dispatch reads");
      }
      const result = JSON.parse(history.read(operation, servedAt));
      log({ operation, servedAt, versionAt: history.reads.at(-1)?.versionAt, value: result });
      return result;
    } catch (error) {
      log({ operation, servedAt, refused: error instanceof Error ? error.message : String(error) });
      throw error;
    }
  };
}

interface JudgeToolRead {
  name: string;
  at: string;
  value: unknown;
}

interface JudgeReadAudit {
  caseId: string;
  requestedAt: string;
  fixedAt: string;
  packet: unknown;
  dispatch: DispatchTrace[];
  tools: JudgeToolRead[];
  answer: string[];
  argument: string[];
}

export function verifyJudgeReads(input: JudgeReadAudit) {
  const { caseId, requestedAt, fixedAt, packet, dispatch, tools, answer, argument } = input;
  const guard = new ReplayRead(requestedAt, [], { answer, argument });
  const after = new ReplayRead(requestedAt, [], { answer, argument: [] });
  const cut = Date.parse(requestedAt);
  const fixed = Date.parse(fixedAt);
  if (!(cut < fixed)) throw new Error(`${caseId}: first verdict has no later commitment time`);
  guard.packet(caseId, JSON.stringify(packet));
  for (const row of dispatch) {
    if (row.refused) continue;
    if (
      !row.versionAt ||
      !(Date.parse(row.versionAt) <= Date.parse(row.servedAt)) ||
      !(Date.parse(row.servedAt) <= cut)
    ) {
      throw new Error(`${row.operation}: missing or later date on a served Dispatch read`);
    }
    guard.packet(row.operation, JSON.stringify(row.value));
  }
  let argumentSeen = false;
  return tools.map((row) => {
    const at = Date.parse(row.at);
    if (!Number.isFinite(at)) throw new Error(`${row.name}: undated judge tool read`);
    if (row.name === "owner_proxy_argument") {
      if (at < fixed || argumentSeen)
        throw new Error(`${row.name}: argument served before first verdict or read twice`);
      argumentSeen = true;
      after.packet(row.name, JSON.stringify(row.value));
    } else {
      if (
        typeof row.value === "object" &&
        row.value !== null &&
        "as_of" in row.value &&
        !(Date.parse(String(row.value.as_of)) <= cut)
      ) {
        throw new Error(`${row.name}: judge tool read dated later than the request`);
      }
      (argumentSeen ? after : guard).packet(row.name, JSON.stringify(row.value));
    }
    return { ...row, servedAt: requestedAt };
  });
}
