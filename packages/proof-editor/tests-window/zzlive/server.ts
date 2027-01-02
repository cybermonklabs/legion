import { type Commit, editOf, type Waiting, type Wire } from "../../src/steps/side";
import { Server as Merging, type Verdict } from "../../src/steps/server";
import { compare } from "../window";

export type { Verdict };

export class Server extends Merging {
  private refused: readonly Wire[] = [];
  override offer(version: number, steps: readonly Wire[]): Commit[] | null {
    const taken = super.offer(version, steps);
    if (!taken) this.refused = steps;
    return taken;
  }
  override merge(waiting: Waiting, blockId?: () => string): { commits: Commit[]; verdicts: Verdict[] } {
    const { doc } = this;
    const since = this.since(waiting.side.version);
    const known = waiting.edits.flatMap(({ key }) => this.verdicts.get(key) ?? []);
    const there = new Set(since.map(({ key }) => editOf(key)));
    const ids: string[] = [];
    const given = JSON.parse(JSON.stringify(waiting)) as Waiting;
    const out = super.merge(waiting, () => {
      const id = blockId?.() ?? "none";
      ids.push(id);
      return id;
    });
    compare({
      doc,
      version: this.log.length - out.commits.length,
      since,
      batch: { version: given.side.version, steps: this.refused, waiting: given },
      known,
      twice: given.edits.some(({ key }) => there.has(key)),
      ids,
      out,
    });
    return out;
  }
}
