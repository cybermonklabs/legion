import type { SnapshotBox, SnapshotRow } from "../src/comparison";
import type { Division, FactNode } from "../src/model";

export type DisplayName = { short: string; full: string };
export type NameBox = (box: SnapshotBox, commit: string) => DisplayName;

const withoutIdPrefix = (name: string) => name.replace(/^(?:[\w.-]+:(?!:))+/, "");

function shortSymbol(full: string, kind: string): string {
  const host = full.match(/^the host ["“]([^"”]+)["”]/)?.[1];
  if (host) return host;
  const config = full.match(/^the host that config key ([\w.]+) names$/)?.[1];
  if (config) return `${config} host`;
  const closures = [...full.matchAll(/::\{closure#(\d+)\}/g)];
  if (closures.length && closures.at(-1)!.index! + closures.at(-1)![0].length === full.length) {
    const owner = shortSymbol(full.slice(0, closures[0].index), "function");
    return `closure #${closures.map((match) => match[1]).join(".")} in ${owner}`;
  }
  if (full.includes("::"))
    return full
      .split("::")
      .slice(kind === "module" ? -1 : -2)
      .join("::");
  if (full.includes("/") && !full.includes(" ")) return full.split("/").at(-1) || full;
  return full;
}

export function comparisonNames(
  nodes: FactNode[],
  division: Division | undefined,
  factsCommit: string | null
): NameBox {
  const main = new Map(nodes.map((node) => [node.id, node.name]));
  const aliases = new Map<string, string>();
  for (const group of division?.parts ?? []) {
    const [piece] = group.pieces;
    if (piece && main.has(piece) && !aliases.has(piece)) aliases.set(piece, group.name);
  }
  return (box, commit) => {
    const currentName = commit === factsCommit ? main.get(box.id) : undefined;
    const alias =
      commit === factsCommit && (box.name === box.id || box.name === currentName)
        ? aliases.get(box.id)
        : undefined;
    const source = box.name === box.id ? currentName || alias || box.name : box.name;
    const full = source === box.id ? withoutIdPrefix(source) : source;
    const short = alias ? alias.split(/: | \(|, /)[0] : shortSymbol(full, box.kind ?? "");
    return { short, full: alias && !full.includes("::") ? alias : full };
  };
}

export function comparisonRowName(
  row: SnapshotRow,
  from: DisplayName,
  to: DisplayName
): DisplayName {
  const verb =
    row.kind === "app/call" ? " calls " : row.kind === "app/closure" ? " creates " : " · ";
  const owner = from.short.split(" in ").at(-1)!;
  const suffix = ` in ${owner}`;
  const second =
    row.kind === "app/closure" && to.short.endsWith(suffix)
      ? to.short.slice(0, -suffix.length)
      : to.short;
  return { short: from.short + verb + second, full: from.full + verb + to.full };
}
