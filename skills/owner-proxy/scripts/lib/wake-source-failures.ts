import type { ProxyFailure } from "./failure-report.ts";

interface ReadFailure {
  cause: string;
  read: string;
  at: string;
  kind?: string;
}

export class SourceReadFailures {
  private readonly groups = new Map<string, { at: string; kind?: string; reads: string[] }>();
  private readonly repeated = new Map<string, ReadFailure>();

  add(failure: ReadFailure, previousFailed = false): void {
    const { cause, read, at, kind } = failure;
    const group = this.groups.get(cause);
    if (group) {
      if (at < group.at) group.at = at;
      if (kind !== group.kind) group.kind = undefined;
      group.reads.push(read);
    } else {
      this.groups.set(cause, { at, kind, reads: [read] });
    }
    if (previousFailed && kind && !this.repeated.has(kind)) this.repeated.set(kind, failure);
  }

  *notices(wakeAt: string): Iterable<ProxyFailure> {
    for (const [cause, { at, kind, reads }] of this.groups) {
      yield {
        type: "source_unreadable",
        key: `source_unreadable:${wakeAt}:${cause}`,
        at,
        kind,
        sourceFailure: cause,
        message:
          reads.length === 1
            ? `${reads[0]} failed: ${cause}`
            : `${reads.length} source reads failed with the same cause (${reads.join(", ")}): ${cause}`,
      };
    }
    for (const [kind, { at, read, cause }] of this.repeated) {
      yield {
        type: "source_unreadable_twice",
        key: `source_unreadable_twice:${kind}:${wakeAt}`,
        at,
        kind,
        message: `${read} failed on consecutive wakes: ${cause}`,
      };
    }
  }
}
