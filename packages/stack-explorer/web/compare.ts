import type {
  Change,
  CommitSide,
  Comparison,
  Mark,
  Picture,
  Snapshot,
  SnapshotRow,
} from "../src/comparison";
import { ROOT, type ViewModel } from "../src/model";
import styles from "./compare.css?inline";
import { comparisonRowName, type DisplayName, type NameBox } from "./comparison-names";

const marks = ["added", "removed", "changed"] as const;
const markLabels: Record<Mark, string> = { added: "Added", removed: "Removed", changed: "Changed" };
const sideLabels: Record<CommitSide, string> = { old: "Older commit", new: "Newer commit" };
const isMark = (mark: Change["mark"]): mark is Mark => marks.some((m) => m === mark);
export type ChangeTarget = { entity: Change["entity"]; id: string };

function changeIdAt(change: Change, side: CommitSide): string | null {
  if (side === "old") return change.mark === "added" ? null : (change.oldId ?? change.id);
  return change.mark === "removed" ? null : change.id;
}

function snapshotView(
  snapshot: Snapshot,
  system: string,
  names: Map<string, DisplayName>
): ViewModel {
  const nodes: ViewModel["nodes"] = Object.create(null);
  nodes[ROOT] = {
    id: ROOT,
    name: system,
    kind: "system",
    parent: null,
    division: true,
    order: 0,
    code: null,
    unresolved: 0,
    children: [],
  };
  snapshot.boxes.forEach((box, order) => {
    nodes[box.id] = {
      id: box.id,
      name: names.get(box.id)!.short,
      kind: box.kind ?? "",
      parent: box.in ?? ROOT,
      division: false,
      order,
      code: null,
      unresolved: 0,
      children: [],
    };
  });
  for (const node of Object.values(nodes))
    if (node.parent !== null) nodes[node.parent].children.push(node.id);
  return {
    system,
    commit: snapshot.commit,
    builtAt: null,
    builtBy: null,
    division: system,
    levels: [],
    nodes,
    lines: snapshot.rows
      .filter((r) => r.shown)
      .map((r) => ({
        id: r.id,
        kind: r.kind,
        from: r.from,
        to: r.to,
        name: r.name,
        direction: r.direction ?? null,
        gates: [],
        words: null,
        coupling: null,
        group: null,
        ends: { from: [], to: [] },
        crosses: r.crosses ?? null,
        resolvedBy: null,
        sources: [{ kind: "generated" }],
        standIn: null,
      })),
    notShown: [],
    notPlaced: [],
    gateCheck: [],
    errors: [],
    gate: [],
    notes: [],
  };
}

function overviewGroups(model: ViewModel, snapshot: Snapshot, outsideLabel: string): ViewModel {
  const roots = snapshot.boxes.filter((box) => box.in === null);
  const labels =
    roots.length >= 80
      ? new Map([
          ["app", "Application code"],
          ["pd", "Protection domains"],
          ["kernel", "Kernel"],
          ["machine", "Machine"],
          ["outside", outsideLabel],
          ["other", "Other boxes"],
        ])
      : new Map([["outside", outsideLabel]]);
  const groups = [...labels]
    .map(([layer, name]) => ({
      layer,
      name,
      children: roots
        .filter((box) => {
          const recorded = box.layer ?? "";
          return recorded === layer || (layer === "other" && !labels.has(recorded));
        })
        .map((box) => box.id),
    }))
    .filter(({ children }) => children.length > 1);
  if (!groups.length) return model;
  const members = new Set(groups.flatMap(({ children }) => children));
  const nodes: ViewModel["nodes"] = Object.assign(Object.create(null), model.nodes);
  const top = nodes[ROOT].children.filter((child) => !members.has(child));
  for (const [index, { layer, name, children }] of groups.entries()) {
    let id = `@comparison/${layer}`;
    while (nodes[id]) id += "-group";
    nodes[id] = {
      id,
      name,
      kind: "",
      parent: ROOT,
      division: false,
      order: snapshot.boxes.length + index,
      code: null,
      unresolved: 0,
      children,
    };
    for (const child of children) nodes[child] = { ...nodes[child], parent: id };
    top.push(id);
  }
  nodes[ROOT] = { ...nodes[ROOT], children: top };
  return { ...model, nodes };
}

function pathTo(model: ViewModel, id: string) {
  const path: ViewModel["nodes"][string][] = [];
  for (let box = model.nodes[id]; box && box.id !== ROOT; box = model.nodes[box.parent!])
    path.unshift(box);
  return path;
}

function focusView(model: ViewModel, target: ChangeTarget, rows: Map<string, SnapshotRow>) {
  const row = target.entity === "row" ? rows.get(target.id) : undefined;
  if ((target.entity === "row" && !row) || (target.entity === "box" && !model.nodes[target.id]))
    return;
  const ends = row ? [...new Set([row.from, row.to])] : [target.id];
  const nodes: ViewModel["nodes"] = Object.create(null);
  nodes[ROOT] = { ...model.nodes[ROOT], children: ends };
  for (const id of ends) nodes[id] = { ...model.nodes[id], parent: ROOT, children: [] };
  const lines = row?.shown ? model.lines.filter((line) => line.id === row.id) : [];
  return { view: { ...model, nodes, lines }, ends };
}

function element<K extends keyof HTMLElementTagNameMap>(
  parent: HTMLElement,
  tag: K,
  text?: string
): HTMLElementTagNameMap[K] {
  const node = document.createElement(tag);
  if (text !== undefined) node.textContent = text;
  parent.append(node);
  return node;
}

const changeJudgmentWords = {
  explained: "Explained",
  true: "Verified",
  disputed: "Disputed",
  "real-unpredictable": "Real, unpredictable",
  false: "False change",
};
const lineMoveJudgmentWords = {
  explained: "Line move explained",
  true: "Line move verified",
  disputed: "Line move disputed",
  "real-unpredictable": "Line move confirmed but could not be predicted",
  false: "Line move incorrect",
};
const expectationJudgmentWords = {
  met: "Expectation met",
  "none-expected-none-seen": "No change, as expected",
  "generator-miss": "Expected change missing",
  "reader-wrong": "Expectation was wrong",
  unresolved: "Reported as unresolved",
  disputed: "Disputed",
};
const originalResultWords = {
  met: "matched",
  missed: "did not match",
  "not-evaluated": "not evaluated",
};

export function comparisonUI(
  data: Comparison,
  system: string,
  nameBox: NameBox,
  outsideLabel: string,
  navigate: (picture: Picture, target?: ChangeTarget) => void
) {
  const boxNames = (snapshot: Snapshot) =>
    new Map(snapshot.boxes.map((box) => [box.id, nameBox(box, snapshot.commit)]));
  const names = { old: boxNames(data.old), new: boxNames(data.new) };
  const model = {
    old: snapshotView(data.old, system, names.old),
    new: snapshotView(data.new, system, names.new),
  };
  const whole = {
    old: overviewGroups(model.old, data.old, outsideLabel),
    new: overviewGroups(model.new, data.new, outsideLabel),
  };
  const rowIndex = (snapshot: Snapshot) => new Map(snapshot.rows.map((row) => [row.id, row]));
  const rows = { old: rowIndex(data.old), new: rowIndex(data.new) };
  const kindNames = new Map(
    [...data.compared, ...data.notCompared].map(({ kind, name }) => [kind, name])
  );
  const kindName = (kind: string) => kindNames.get(kind) || kind;
  const groups = {
    added: data.changes.filter((change) => change.mark === "added"),
    removed: data.changes.filter((change) => change.mark === "removed"),
    changed: data.changes.filter((change) => change.mark === "changed"),
  };
  const boxMarks = { old: new Map<string, Mark>(), new: new Map<string, Mark>() };
  const rowMarks = { old: new Map<string, Mark>(), new: new Map<string, Mark>() };
  type EndMark = { row: string; mark: Mark; held: boolean; shown: boolean };
  const markedEnds = { old: new Map<string, EndMark[]>(), new: new Map<string, EndMark[]>() };
  for (const change of data.changes) {
    if (!isMark(change.mark)) continue;
    const index = change.entity === "box" ? boxMarks : rowMarks;
    for (const side of ["old", "new"] as const) {
      const id = changeIdAt(change, side);
      if (id !== null) index[side].set(id, change.mark);
    }
  }
  const changedInside = { old: new Set<string>(), new: new Set<string>() };
  for (const side of ["old", "new"] as const) {
    const include = (id: string) => {
      for (
        let parent = whole[side].nodes[id]?.parent;
        parent && parent !== ROOT;
        parent = whole[side].nodes[parent].parent
      ) {
        if (changedInside[side].has(parent)) break;
        changedInside[side].add(parent);
      }
    };
    for (const id of boxMarks[side].keys()) include(id);
    for (const [id, mark] of rowMarks[side]) {
      const row = rows[side].get(id);
      if (!row) continue;
      for (const end of new Set([row.from, row.to])) {
        include(end);
        const marks = markedEnds[side].get(end) ?? [];
        marks.push({ row: id, mark, held: row.shown === false, shown: row.shown === true });
        markedEnds[side].set(end, marks);
      }
    }
  }
  let picture: Picture = "wanted";
  let view: ViewModel | null = null;
  let focus: ChangeTarget | undefined;
  let listOpen = false;
  let chosen: HTMLButtonElement | undefined;
  const endMark = (
    side: CommitSide,
    id: string,
    showConnections: boolean
  ): Pick<EndMark, "mark" | "held"> | undefined => {
    const changes = markedEnds[side].get(id)?.filter(({ shown }) => showConnections || !shown);
    if (!changes?.length) return;
    if (focus?.entity === "row") return changes.find(({ row }) => row === focus?.id);
    const [first] = changes;
    return {
      mark: changes.every(({ mark }) => mark === first.mark) ? first.mark : "changed",
      held: changes.every(({ held }) => held),
    };
  };
  const top = document.getElementById("top")!;
  const sidePanel = document.getElementById("panel")!;
  element(document.head, "style", styles);
  const toolbar = document.createElement("div");
  toolbar.id = "comparison-toolbar";
  top.after(toolbar);
  const trails = document.createElement("div");
  trails.id = "comparison-paths";
  trails.hidden = true;
  trails.setAttribute("aria-label", "Groups at this commit");
  toolbar.after(trails);
  const label = element(toolbar, "label", "Picture");
  label.htmlFor = "comparison-view";
  const select = element(toolbar, "select");
  select.id = "comparison-view";
  element(select, "option", "Wanted design").value = "wanted";
  for (const side of ["old", "new"] as const) {
    const option = element(
      select,
      "option",
      `${sideLabels[side]} ${data[side].commit.slice(0, 12)}`
    );
    option.value = side;
    option.title = data[side].commit;
  }
  select.onchange = () => navigate(select.value as Picture);
  const openList = element(toolbar, "button", "Changes");
  openList.setAttribute("aria-controls", "comparison-panel");
  const showWhole = element(toolbar, "button", "Show whole commit picture");
  showWhole.id = "comparison-all";
  showWhole.onclick = () => navigate(picture);
  const legend = element(toolbar, "span");
  legend.id = "comparison-key";
  legend.setAttribute("aria-label", "Comparison marks");
  for (const mark of marks) element(legend, "span", markLabels[mark]).dataset.changeMark = mark;
  const status = element(toolbar, "span");
  const panel = document.createElement("aside");
  panel.id = "comparison-panel";
  panel.setAttribute("aria-label", "Changes between commits");
  panel.addEventListener("keydown", (event) => {
    if (!event.altKey && event.key.startsWith("Arrow")) event.stopPropagation();
  });
  sidePanel.after(panel);
  const source = element(panel, "section");
  source.id = "comparison-box-source";
  source.hidden = true;
  source.setAttribute("aria-live", "polite");
  element(panel, "h2", "Changes between commits");
  if (
    data.draft &&
    [data.old, data.new].some((side) => side.boxes.some((box) => box.kind === null))
  ) {
    element(panel, "p", "Some box details are unavailable in this draft.");
  }
  const commits = element(panel, "p");
  for (const side of ["old", "new"] as const) {
    if (side === "new") element(commits, "br");
    element(commits, "span", `${sideLabels[side]} ${data[side].commit.slice(0, 12)}`).title =
      data[side].commit;
  }
  const omittedModules = [...new Set(data.notCompared.map(({ module }) => module).filter(Boolean))];
  if (omittedModules.length) {
    const modules = element(panel, "p");
    modules.id = "comparison-omitted-modules";
    element(modules, "strong", "Modules not compared");
    element(modules, "br");
    element(modules, "span", omittedModules.join(", "));
  }
  if (data.expectations) {
    const { matched, notEvaluated, unmatched, notReported, readerWrong } = data.expectations;
    const results = element(panel, "p");
    results.id = "comparison-expectations";
    element(results, "strong", "Expected changes");
    element(results, "br");
    results.append(`${matched} matched · ${notEvaluated} not evaluated · `);
    element(results, "span", `${unmatched} did not match`).id = "comparison-unmatched";
    if (notReported !== undefined) {
      results.append(
        ` · ${notReported} real ${notReported === 1 ? "change" : "changes"} not reported`
      );
    }
    if (readerWrong !== undefined) {
      results.append(
        ` · ${readerWrong} ${readerWrong === 1 ? "expectation" : "expectations"} marked wrong`
      );
    }
  }
  if (data.reporting && !data.judgments?.outcomes) {
    const { counts, unresolved } = data.reporting;
    const summary = element(panel, "p");
    summary.id = "comparison-reporting";
    element(summary, "strong", "How expected changes were reported");
    element(summary, "br");
    summary.append(
      `${counts.reported} reported · ${counts.unresolved} reported as unresolved · ${counts.silent} not reported · ${counts.notEvaluated} in kinds not compared`
    );
    if (unresolved.length) {
      const group = element(panel, "details");
      group.id = "comparison-unresolved";
      element(group, "summary", `Reported as unresolved (${unresolved.length.toLocaleString()})`);
      const list = element(group, "ul");
      for (const { kind, reasons } of unresolved) {
        const item = element(list, "li");
        item.setAttribute("data-unresolved-item", "");
        if (kind) element(item, "strong", kindName(kind));
        for (const { what, why } of reasons) {
          element(item, "p", why);
          if (what !== why) element(item, "p", what);
        }
      }
    }
  }
  if (data.judgments) {
    const { counts, expectations, dropped, outcomes } = data.judgments;
    const results = element(panel, "p");
    results.id = "comparison-verdicts";
    element(results, "strong", "Checked changes");
    element(results, "br");
    const otherCounts = outcomes ? ` · ${counts.true} verified · ${counts.disputed} disputed` : "";
    results.append(
      `${counts.explained} explained${otherCounts} · ${counts["real-unpredictable"]} real, unpredictable · ${counts.false} false`
    );
    if (outcomes) {
      const reporting = element(panel, "p");
      reporting.id = "comparison-reporting";
      element(reporting, "strong", "How expected changes were reported");
      element(reporting, "br");
      reporting.append(
        [
          `${outcomes.reported} reported`,
          `${outcomes["could-not-resolve"]} reported as unresolved`,
          `${outcomes.disputed} disputed`,
          `${outcomes.silent} not reported`,
          `${outcomes["no-change-held"]} no change, as expected`,
          `${outcomes["entry-wrong"]} ${outcomes["entry-wrong"] === 1 ? "expectation" : "expectations"} marked wrong`,
        ].join(" · ")
      );
    }
    const misses = expectations.filter((item) => item.verdict === "generator-miss");
    if (misses.length) {
      const missing = element(panel, "section");
      missing.id = "comparison-generator-misses";
      element(missing, "h3", `Real changes not reported (${misses.length.toLocaleString()})`);
      const list = element(missing, "ul");
      for (const { what, kind, reason } of misses) {
        const entry = element(list, "li");
        entry.setAttribute("data-generator-miss", "");
        element(entry, "strong", what || kindName(kind));
        element(entry, "p", "A real change the generator did not report");
        if (reason) element(entry, "p", reason);
      }
    }
    const unresolved = expectations.filter(({ verdict }) => verdict === "unresolved");
    if (unresolved.length) {
      const group = element(panel, "details");
      group.id = "comparison-unresolved";
      element(group, "summary", `Reported as unresolved (${unresolved.length.toLocaleString()})`);
      const list = element(group, "ul");
      for (const { kind, what, reason } of unresolved) {
        const item = element(list, "li");
        item.setAttribute("data-unresolved-item", "");
        element(item, "strong", kindName(kind));
        if (what) element(item, "p", what);
        if (reason) element(item, "p", reason);
      }
    }
    const judgments = element(panel, "details");
    judgments.id = "comparison-expectation-verdicts";
    element(
      judgments,
      "summary",
      `Expectation judgments (${expectations.length.toLocaleString()})`
    );
    const list = element(judgments, "ul");
    for (const item of expectations) {
      const entry = element(list, "li");
      entry.dataset.expectationVerdict = item.verdict;
      element(entry, "strong", expectationJudgmentWords[item.verdict]);
      element(entry, "p", [kindName(item.kind), item.what].filter(Boolean).join(" · "));
      if (item.before)
        element(
          entry,
          "p",
          `Before judgment · ${item.before.matched} matched · ${item.before.missed} did not match`
        );
      if (item.original)
        element(entry, "p", `Original result · ${originalResultWords[item.original]}`);
      if (item.reason) element(entry, "p", item.reason);
    }
    if (dropped.length) {
      const other = element(panel, "details");
      element(
        other,
        "summary",
        `Changes to entries left out of the picture (${dropped.length.toLocaleString()})`
      );
      const list = element(other, "ul");
      for (const item of dropped) {
        const entry = element(list, "li");
        element(entry, "strong", item.what);
        const reason = element(
          entry,
          "p",
          [changeJudgmentWords[item.verdict], item.reason].filter(Boolean).join(" · ")
        );
        reason.dataset.droppedVerdict = item.verdict;
      }
    }
  }
  const details = element(panel, "div");
  details.hidden = true;
  details.className = "comparison-detail";
  details.setAttribute("aria-live", "polite");
  const nav = element(panel, "nav");
  nav.setAttribute("aria-label", "Find changes by type");
  const canOpen = (change: Change, side: CommitSide) => {
    const id = changeIdAt(change, side);
    if (id === null) return false;
    return change.entity === "box" ? Boolean(model[side].nodes[id]) : rows[side].has(id);
  };
  const boxName = (side: CommitSide, id: string) =>
    names[side].get(id) ?? { short: "Unnamed box", full: "Unnamed box" };
  const rowName = (side: CommitSide, id: string, kind: string) => {
    const row = rows[side].get(id);
    if (!row) return { short: kindName(kind), full: kindName(kind) };
    return comparisonRowName(row, boxName(side, row.from), boxName(side, row.to));
  };
  const path = (side: CommitSide, id: string) =>
    pathTo(model[side], id)
      .map((box) => box.name)
      .join(" / ");
  const showPaths = (side: CommitSide, ends: string[]) => {
    for (const id of ends) {
      const line = element(trails, "div");
      line.dataset.pathFor = id;
      element(line, "strong", boxName(side, id).short).title = boxName(side, id).full;
      const groups = element(line, "small");
      const parents = pathTo(model[side], id).slice(0, -1);
      if (!parents.length) groups.textContent = "Top level";
      for (const box of parents) {
        const name = boxName(side, box.id);
        const crumb = element(groups, "span", name.short);
        crumb.dataset.groupId = box.id;
        crumb.title = name.full;
      }
      groups.title = parents.map((box) => boxName(side, box.id).full).join(" › ");
    }
  };
  const showCitationMoves = (parent: HTMLElement, lines: Change["lines"]) => {
    if (!lines?.length) return;
    const list = element(parent, "ul");
    for (const line of lines) element(list, "li", `${line.file}, line ${line.old} → ${line.new}`);
  };
  const showDetail = (change: Change, name: string) => {
    details.replaceChildren();
    details.hidden = false;
    element(details, "h3", name);
    if (change.judgment) {
      const { verdict, reason } = change.judgment;
      const judgment =
        change.mark === "moved"
          ? lineMoveJudgmentWords[verdict]
          : verdict === "real-unpredictable"
            ? "Independently checked · Real change"
            : changeJudgmentWords[verdict];
      element(details, "p", [judgment, reason].filter(Boolean).join(" · ")).dataset.changeVerdict =
        verdict;
    }
    if (change.fields?.length) {
      const fieldNames: Record<string, string> = {
        from: "first end",
        to: "second end",
        ends: "code locations",
        crosses: "what crosses",
        in: "group",
        where: "source location",
        linked_by: "linked bytes",
        resolved_by: "how the connection was found",
      };
      element(
        details,
        "p",
        `Changed ${change.fields.map((field) => fieldNames[field] ?? field.replace(/[_-]/g, " ")).join(", ")}`
      );
    }
    for (const side of ["old", "new"] as const) {
      const id = changeIdAt(change, side);
      const row = id !== null && change.entity === "row" ? rows[side].get(id) : undefined;
      const value = row
        ? `${path(side, row.from)} · ${path(side, row.to)}`
        : id !== null && change.entity === "box"
          ? path(side, id)
          : null;
      const p = element(details, "p");
      element(p, "b", `${sideLabels[side]} `);
      p.append(value || "Absent");
      const where = id === null ? undefined : change[side]?.where;
      if (where) {
        element(details, "p", `${where.file}:${where.line}`);
        if (where.symbol) element(element(details, "p"), "code", where.symbol);
      }
      if (row && !row.shown) {
        const known = row.shown === false;
        const reason =
          row.why === "not yet checked against the code since it changed"
            ? "A check in this connection’s review unit has not passed."
            : row.why;
        const state = known ? "Held · No line drawn." : "Publication state unknown.";
        element(details, "p", [state, reason].filter(Boolean).join(" ")).dataset.publicationState =
          known ? "held" : "unknown";
      }
      if (row?.ownBytes !== undefined) {
        element(
          details,
          "p",
          `${row.ownBytes.toLocaleString("en-US")} own bytes`
        ).dataset.ownBytes = String(row.ownBytes);
      }
      if (row?.shown) {
        if (row.ends?.from?.length || row.ends?.to?.length) {
          const code = element(details, "details");
          element(code, "summary", `${sideLabels[side]} code locations`);
          const citations = element(code, "ul");
          for (const location of [...(row.ends.from ?? []), ...(row.ends.to ?? [])])
            element(citations, "li", `${location.file}:${location.line}`);
        }
        if (Array.isArray(row.crosses)) {
          const facts = row.crosses
            .map((entry) =>
              typeof entry === "string"
                ? entry
                : [entry?.what, entry?.type].filter(Boolean).join(" · ")
            )
            .filter(Boolean);
          if (facts.length) element(details, "p", facts.join(" / "));
        }
      }
    }
    showCitationMoves(details, change.lines);
  };
  const entries: {
    change: Change;
    name: string;
    item: HTMLLIElement;
    button: HTMLButtonElement;
  }[] = [];
  const selectEntry = (entry?: (typeof entries)[number]) => {
    chosen?.removeAttribute("aria-current");
    chosen = entry?.button;
    if (!entry) {
      details.remove();
      return;
    }
    entry.button.setAttribute("aria-current", "true");
    entry.item.append(details);
    showDetail(entry.change, entry.name);
  };
  const addEntries = (parent: HTMLElement, items: Change[]) => {
    const list = element(parent, "ol");
    for (const change of items) {
      const side: CommitSide = change.mark === "added" || canOpen(change, "new") ? "new" : "old";
      const id = changeIdAt(change, side) ?? change.id;
      const display = change.entity === "box" ? boxName(side, id) : rowName(side, id, change.kind);
      const name = display.short;
      const item = element(list, "li");
      const button = element(item, "button");
      element(button, "strong", name).className = "comparison-item-name";
      if (display.full !== name) {
        const fullPath = element(button, "small", display.full);
        fullPath.className = "comparison-item-path";
        fullPath.title = display.full;
      }
      button.dataset.changeId = change.id;
      button.dataset.entity = change.entity;
      button.dataset.mark = change.mark;
      if (change.judgment) {
        const { verdict, reason } = change.judgment;
        const badge = element(
          button,
          "small",
          (change.mark === "moved" ? lineMoveJudgmentWords : changeJudgmentWords)[verdict]
        );
        badge.dataset.changeVerdict = verdict;
        if (reason) badge.title = reason;
      }
      if (change.entity === "row" && !rows[side].get(id)?.shown)
        element(button, "small", "No line drawn · Open both ends");
      const entry = { change, name, item, button };
      entries.push(entry);
      button.onclick = () => {
        selectEntry(entry);
        const target =
          change.mark === "removed"
            ? "old"
            : change.mark === "added"
              ? "new"
              : picture !== "wanted" && canOpen(change, picture)
                ? picture
                : side;
        const id = changeIdAt(change, target);
        if (id !== null && canOpen(change, target)) navigate(target, { entity: change.entity, id });
      };
    }
  };
  for (const mark of marks) {
    const text = `${markLabels[mark]} (${groups[mark].length.toLocaleString()})`;
    const button = element(nav, "button", text);
    button.dataset.changeMark = mark;
    const heading = element(panel, "h3", text);
    heading.tabIndex = -1;
    button.onclick = () => {
      heading.scrollIntoView({ block: "start" });
      heading.focus({ preventScroll: true });
    };
    if (groups[mark].length) addEntries(panel, groups[mark]);
  }
  const stateChanges = data.changes.filter((change) => change.mark === "state");
  if (stateChanges.length) {
    const group = element(panel, "details");
    element(
      group,
      "summary",
      `Changes in which connections are shown (${stateChanges.length.toLocaleString()})`
    );
    addEntries(group, stateChanges);
  }
  const movedByKind = Map.groupBy(
    data.changes.filter(({ mark }) => mark === "moved"),
    ({ kind }) => kind ?? "unknown"
  );
  const droppedMovesByModule = Map.groupBy(data.droppedMoves, ({ module }) => module);
  if (movedByKind.size || droppedMovesByModule.size) {
    const section = element(panel, "section");
    section.id = "comparison-moved";
    section.setAttribute("aria-label", "Citation line moves");
    const fold = (kind: string, label: string, count: number) => {
      const group = element(section, "details");
      group.dataset.movedKind = kind;
      element(
        group,
        "summary",
        `${label}: ${count.toLocaleString("en-US")} moved (line numbers only)`
      );
      return group;
    };
    for (const [kind, items] of movedByKind) {
      addEntries(
        fold(
          kind,
          kind === "unknown" ? "Boxes with no recorded kind" : kindName(kind),
          items.length
        ),
        items
      );
    }
    for (const [module, items] of droppedMovesByModule) {
      const group = fold(`dropped:${module}`, `Left out of the picture · ${module}`, items.length);
      const list = element(group, "ul");
      for (const { what, lines, judgment } of items) {
        const item = element(list, "li");
        item.setAttribute("data-citation-move", "");
        element(item, "strong", what);
        if (judgment) {
          element(
            item,
            "p",
            [lineMoveJudgmentWords[judgment.verdict], judgment.reason].filter(Boolean).join(" · ")
          ).dataset.droppedVerdict = judgment.verdict;
        }
        showCitationMoves(item, lines);
      }
    }
  }
  const coverage = element(panel, "details");
  element(
    coverage,
    "summary",
    `Connection kinds compared (${data.compared.length.toLocaleString()})`
  );
  const compared = element(coverage, "ul");
  for (const kind of data.compared) element(compared, "li", kind.name);
  const omitted = element(panel, "details");
  element(
    omitted,
    "summary",
    `Connection kinds not compared (${data.notCompared.length.toLocaleString()})`
  );
  const notCompared = element(omitted, "ul");
  for (const kind of data.notCompared) element(notCompared, "li", `${kind.name} — ${kind.reason}`);
  nav.before(coverage, omitted);
  if (data.reviewState?.length) {
    const state = element(panel, "details");
    state.id = "comparison-review-state";
    element(state, "summary", "Shown and held connections by kind");
    const list = element(state, "ul");
    const count = (value: number) => value.toLocaleString("en-US");
    const totals = (value: NonNullable<Comparison["reviewState"]>[number]["old"]) =>
      value ? `${count(value.shown)} shown, ${count(value.held)} held` : "unknown";
    for (const { kind, name, old, new: newer, shownToHeld, heldToShown } of data.reviewState) {
      const item = element(list, "li");
      item.dataset.kind = kind;
      element(item, "strong", name);
      const transitions =
        shownToHeld === null || heldToShown === null
          ? "Changes unknown"
          : `${count(shownToHeld)} shown to held, ${count(heldToShown)} held to shown`;
      item.append(` · Older ${totals(old)} · Newer ${totals(newer)} · ${transitions}`);
    }
    nav.before(state);
  }

  const removedInPicture = groups.removed.filter((change) => canOpen(change, "old")).length;
  const updatePanels = () => {
    panel.hidden = !listOpen;
    sidePanel.hidden = listOpen || (picture !== "wanted" && source.hidden);
    if (listOpen || picture === "wanted") {
      if (source.parentElement !== panel) panel.prepend(source);
    } else if (!source.hidden && source.parentElement !== sidePanel) {
      sidePanel.replaceChildren(source);
    }
    document.body.classList.toggle("comparison-full-picture", sidePanel.hidden && panel.hidden);
  };
  const showBoxSource = (id: string | null, open?: { name: string; action: () => void }) => {
    const side = picture === "wanted" ? undefined : picture;
    if (
      id === source.dataset.box &&
      side &&
      Boolean(open) === Boolean(source.querySelector("button"))
    )
      return;
    const box = side && id ? data[side].boxes.find((item) => item.id === id) : undefined;
    const show = Boolean(side && id && (box || open));
    if (!show && source.hidden) return;
    source.replaceChildren();
    source.hidden = !show;
    delete source.dataset.box;
    if (show && side && id) {
      source.dataset.box = id;
      const name = names[side].get(id);
      element(source, "h2", name?.short ?? open?.name).title = name?.full ?? open?.name ?? "";
      if (open) element(source, "button", "Open this box").onclick = open.action;
      if (box) {
        element(
          source,
          "p",
          `Source at ${sideLabels[side].toLowerCase()} ${data[side].commit.slice(0, 12)}`
        );
        const where = box.where;
        element(
          source,
          "p",
          where ? `${where.file}:${where.line}` : "No source location recorded."
        ).dataset.historicalBoxSource = box.id;
      }
    }
    updatePanels();
  };
  const setList = (open: boolean) => {
    listOpen = open;
    updatePanels();
    openList.setAttribute("aria-expanded", String(open));
  };
  openList.onclick = () => setList(!listOpen);
  setList(false);
  const setPicture = (next: Picture, target?: ChangeTarget) => {
    const changed = picture !== next;
    if (changed || focus?.entity !== target?.entity || focus?.id !== target?.id) {
      const selected =
        next !== "wanted" && target ? focusView(model[next], target, rows[next]) : undefined;
      const selectedTarget = selected ? target : undefined;
      focus = selectedTarget;
      view = selected?.view ?? (next === "wanted" ? null : whole[next]);
      trails.replaceChildren();
      if (next !== "wanted" && selected) showPaths(next, selected.ends);
      trails.hidden = !selected;
      const entry =
        next !== "wanted" && selectedTarget
          ? entries.find(
              ({ change }) =>
                change.entity === selectedTarget.entity &&
                changeIdAt(change, next) === selectedTarget.id
            )
          : undefined;
      selectEntry(entry);
    }
    picture = next;
    if (changed) showBoxSource(null);
    select.value = picture;
    showWhole.hidden = !focus;
    legend.hidden = picture === "wanted";
    document.body.dataset.comparisonPicture = picture;
    const removed = `${removedInPicture.toLocaleString()} removed ${removedInPicture === 1 ? "item" : "items"} in the older picture`;
    status.textContent = [data.draft ? "Draft comparison" : "", picture === "new" ? removed : ""]
      .filter(Boolean)
      .join(" · ");
    if (changed) setList(picture !== "wanted");
  };
  setPicture("wanted");

  return {
    get picture() {
      return picture;
    },
    get view() {
      return view;
    },
    get focus() {
      return focus;
    },
    fullBoxName: (id: string) => (picture === "wanted" ? undefined : names[picture].get(id)?.full),
    setPicture,
    showBoxSource,
    boxMark: (id: string, showConnections = false): Mark | null => {
      if (picture === "wanted") return null;
      const connection = endMark(picture, id, showConnections);
      if (focus?.entity === "row" && connection) return connection.mark;
      return (
        boxMarks[picture].get(id) ??
        connection?.mark ??
        (!focus && changedInside[picture].has(id) ? "changed" : null)
      );
    },
    boxMarkText: (id: string, showConnections = false) => {
      if (picture === "wanted") return;
      const connection = endMark(picture, id, showConnections);
      if (connection && (focus?.entity === "row" || !boxMarks[picture].has(id))) {
        return `${connection.held ? "Held connection" : "Connection"} ${connection.mark}`;
      }
      if (!focus && !boxMarks[picture].has(id) && changedInside[picture].has(id))
        return "Changes inside";
    },
    lineMark: (ids: readonly string[], focus: string | null): Mark | null => {
      if (picture === "wanted") return null;
      const index = rowMarks[picture];
      if (focus && ids.includes(focus)) return index.get(focus) ?? null;
      const found = new Set(ids.map((id) => index.get(id)).filter(Boolean));
      return found.size > 1 ? "changed" : (found.values().next().value ?? null);
    },
  };
}
