import { ROOT, type ViewModel } from "../src/model";
import type { PageWords } from "../src/page-words";

const PAGE_SIZE = 8;

export interface BoxViewGroup {
  id: string;
  name: string;
  owner: string;
  parent: string;
  children: string[];
  sameNeighbours: boolean;
}

export class BoxViews {
  private groups = new Map<string, BoxViewGroup>();
  private pages = new Map<string, string[]>();
  private scopes = new Map<string, string[]>();
  private neighbours = new Map<string, Map<string, Set<string>>>();

  constructor(
    private model: ViewModel,
    private kindNames?: Record<string, string>,
    private groupChildren = true,
    private individualChildren?: ReadonlySet<string>,
    private foldWords?: PageWords["foldWords"]
  ) {}

  private chain(id: string): string[] {
    let path = this.scopes.get(id);
    if (!path) {
      const parent = this.model.nodes[id]?.parent;
      path = parent ? [...this.chain(parent), id] : [id];
      this.scopes.set(id, path);
    }
    return path;
  }

  private links(owner: string) {
    const cached = this.neighbours.get(owner);
    if (cached) return cached;
    const path = new Set(this.chain(owner));
    const links = new Map<string, Set<string>>();
    const end = (id: string) => {
      const chain = this.chain(id),
        at = chain.indexOf(owner);
      return at >= 0
        ? { id: chain[at + 1], child: true }
        : { id: chain.find((id) => !path.has(id)) ?? id, child: false };
    };
    for (const row of this.model.lines) {
      const a = end(row.from),
        b = end(row.to);
      if (!a.id || !b.id || a.id === b.id) continue;
      for (const [from, to] of [
        [a, b],
        [b, a],
      ]) {
        if (!from.child) continue;
        const set = links.get(from.id!) ?? new Set<string>();
        set.add(to.id!);
        links.set(from.id!, set);
      }
    }
    this.neighbours.set(owner, links);
    return links;
  }

  groupName(ids: string[]): string {
    const first = this.model.nodes[ids[0]];
    const prefix = (id: string) => this.model.nodes[id].name.match(/^(.*?)[ _:#-]+\d+$/)?.[1];
    const name = prefix(ids[0]);
    const label =
      name && ids.every((id) => prefix(id) === name)
        ? name
        : (this.kindNames?.[first.kind] ?? first.kind.replaceAll("-", " "));
    const plural = label.endsWith("s") ? label : label.endsWith("box") ? `${label}es` : `${label}s`;
    const count = ids.every((id) => this.model.nodes[id].kind === first.kind)
      ? `${ids.length} ${plural}`
      : `${ids.length} boxes`;
    const words = this.foldWords;
    if (!words || !ids.every((id) => this.model.nodes[id].division)) return count;
    const names = ids.map((id) => this.model.nodes[id].name);
    const list =
      names.length > 3
        ? words.more
            .replace("{names}", () => names.slice(0, 3).join(", "))
            .replace("{n}", () => String(names.length - 3))
        : words.and
            .replace("{names}", () => names.slice(0, -1).join(", "))
            .replace("{last}", () => names.at(-1)!);
    return words.name.replace("{count}", () => count).replace("{names}", () => list);
  }

  group(id: string): BoxViewGroup | undefined {
    const encoded = /^@view:(.+):(\d+(?:\.\d+)*)$/.exec(id);
    if (encoded) {
      const [, owner, path] = encoded;
      let parent: string;
      try {
        parent = decodeURIComponent(owner);
      } catch {
        return undefined;
      }
      if (!Object.hasOwn(this.model.nodes, parent)) return undefined;
      for (const step of path.split(".")) {
        const child = this.children(parent)[Number(step)];
        if (!child || !this.groups.has(child)) return undefined;
        parent = child;
      }
    }
    return this.groups.get(id);
  }

  children(id: string): string[] {
    const cached = this.pages.get(id);
    if (cached) return cached;
    const parent = this.groups.get(id);
    const direct =
      parent?.children ??
      [...(this.model.nodes[id]?.children ?? [])].sort((a, b) => {
        const left = this.model.nodes[a],
          right = this.model.nodes[b];
        return (
          Number(right.division) - Number(left.division) ||
          (left.division && right.division
            ? left.order - right.order
            : left.kind.localeCompare(right.kind)) ||
          left.name.localeCompare(right.name) ||
          a.localeCompare(b)
        );
      });
    if (!this.groupChildren || direct.length < 2) {
      this.pages.set(id, direct);
      return direct;
    }
    const owner = parent?.owner ?? id;
    const cohorts = new Map<string, string[]>();
    const neighbours = parent?.sameNeighbours ? null : this.links(owner);
    const named = (child: string) =>
      !!this.model.nodes[child].division && !!this.links(owner).get(child)?.size;
    for (const child of direct) {
      const node = this.model.nodes[child];
      const key =
        neighbours && !this.individualChildren?.has(child) && !named(child)
          ? JSON.stringify([node.kind, [...(neighbours.get(child) ?? [])].sort()])
          : child;
      const set = cohorts.get(key) ?? [];
      set.push(child);
      cohorts.set(key, set);
    }
    const units = [...cohorts.values()];
    const alone = (unit: string[]) => unit.length === 1 && named(unit[0]);
    const kept = units.filter(alone).length;
    const width = Math.ceil((units.length - kept) / Math.max(1, PAGE_SIZE - kept));
    const prefix = parent ? `${id}.` : `@view:${encodeURIComponent(owner)}:`;
    const pages: string[] = [];
    let slice: string[][] = [];
    const fold = () => {
      const kids = slice.flat();
      if (kids.length === 1) pages.push(kids[0]);
      else if (kids.length) {
        const group = `${prefix}${pages.length}`;
        this.groups.set(group, {
          id: group,
          owner,
          parent: id,
          children: kids,
          name: this.groupName(kids),
          sameNeighbours: !!parent?.sameNeighbours || slice.length === 1,
        });
        pages.push(group);
      }
      slice = [];
    };
    for (const unit of units) {
      if (alone(unit)) {
        pages.push(unit[0]);
        continue;
      }
      slice.push(unit);
      if (slice.length === width) fold();
    }
    fold();
    this.pages.set(id, pages);
    return pages;
  }

  containing(id: string): string {
    let room = this.model.nodes[id]?.parent ?? ROOT;
    while (!this.children(room).includes(id)) {
      const group = this.children(room).find((child) =>
        this.groups.get(child)?.children.includes(id)
      );
      if (!group) break;
      room = group;
    }
    return room;
  }

  rooms(id = ROOT): string[] {
    return [
      id,
      ...this.children(id)
        .filter((child) => this.children(child).length)
        .flatMap((child) => this.rooms(child)),
    ];
  }

  outerScope(room: string): string {
    return this.group(room)?.owner ?? room;
  }

  path(room: string): string[] {
    const path: string[] = [];
    for (let id = room; ; ) {
      path.unshift(id);
      if (id === ROOT) break;
      id = this.group(id)?.parent ?? this.containing(id);
    }
    return path;
  }

  project(
    room: string,
    path: string[],
    direct = this.children(room)
  ): { id: string; outside: boolean } | null {
    if (!path.length) return null;
    const scope = this.outerScope(room);
    const at = path.indexOf(scope);
    if (at >= 0) {
      const child = path[at + 1];
      if (!child) return room === ROOT ? null : { id: scope, outside: room !== scope };
      if (direct.includes(child)) return { id: child, outside: false };
      const group = direct.find((id) => this.groups.get(id)?.children.includes(child));
      if (group) return { id: group, outside: false };
      return { id: child, outside: true };
    }
    const scopePath = new Set(this.path(scope));
    const boundary = path.find((id) => !scopePath.has(id));
    return { id: boundary ?? path[path.length - 1], outside: true };
  }
}
