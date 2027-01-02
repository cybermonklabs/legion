import type { Node } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { blockIdOf } from "./editor/schema/block-ids";
import { OUTLINE_HIDDEN_ATTR } from "./fold-anchor";
import { outlineFoldsKey } from "./outliner-folds";
import { paragraphSource } from "./paragraph-source";

export interface LineHost {
  readonly blockId?: string;
  readonly element: HTMLElement;
  readonly source: string;
}

export interface EditorLineHosts {
  readonly accepts: (source: string) => boolean;
  readonly replaces?: (source: string, paragraph: Node) => boolean;
  readonly changed: (hosts: readonly LineHost[]) => void;
}

interface Configuration {
  readonly hosts: EditorLineHosts;
  readonly document: Document;
}

interface HostedLine {
  readonly host: LineHost;
  readonly position: number;
}

interface LineHostState {
  readonly configuration: Configuration | null;
  readonly lines: ReadonlyMap<string, HostedLine>;
  readonly decorations: DecorationSet;
}

const key = new PluginKey<LineHostState>("dispatch-line-hosts");
const empty: LineHostState = {
  configuration: null,
  lines: new Map(),
  decorations: DecorationSet.empty,
};

function decorate(doc: Node, configuration: Configuration, previous: LineHostState): LineHostState {
  const { hosts, document } = configuration;
  const lines = new Map<string, HostedLine>();
  const occurrences = new Map<string, number>();
  const decorations: Decoration[] = [];
  doc.forEach((node, offset) => {
    const source = paragraphSource(node);
    if (source === undefined || !hosts.accepts(source)) return;
    const blockId = blockIdOf(node);
    const occurrence = (occurrences.get(source) ?? 0) + 1;
    occurrences.set(source, occurrence);
    const slot = JSON.stringify([blockId ?? occurrence, source]);
    let host = previous.lines.get(slot)?.host;
    if (host === undefined) {
      const element = document.createElement("div");
      element.contentEditable = "false";
      element.dataset.lineHost = "";
      element.dataset.quoteSkip = "";
      host = blockId === null ? { element, source } : { blockId, element, source };
    }
    lines.set(slot, { host, position: offset });
    const end = offset + node.nodeSize;
    if (hosts.replaces?.(source, node)) {
      decorations.push(Decoration.node(offset, end, { hidden: "" }));
    }
    decorations.push(
      Decoration.widget(end, host.element, {
        ignoreSelection: true,
        key: slot,
        side: 1,
        stopEvent: () => true,
      })
    );
  });
  return { configuration, lines, decorations: DecorationSet.create(doc, decorations) };
}

function followFolds(state: EditorState, lines: LineHostState["lines"]): void {
  const folds = outlineFoldsKey.getState(state)?.decorations;
  for (const { host, position } of lines.values()) {
    const folded = folds?.hides(position) ?? false;
    host.element.toggleAttribute(OUTLINE_HIDDEN_ATTR, folded);
    host.element.toggleAttribute("hidden", folded);
  }
}

export const lineHostsPlugin = $prose(
  () =>
    new Plugin<LineHostState>({
      key,
      state: {
        init: () => empty,
        apply(transaction, previous) {
          const setting = transaction.getMeta(key) as Configuration | null | undefined;
          if (setting === undefined && !transaction.docChanged) return previous;
          const configuration = setting === undefined ? previous.configuration : setting;
          return configuration === null
            ? empty
            : decorate(transaction.doc, configuration, previous);
        },
      },
      props: {
        decorations: (state) => key.getState(state)?.decorations,
      },
      view(view) {
        followFolds(view.state, (key.getState(view.state) ?? empty).lines);
        return {
          update(view, before) {
            const current = key.getState(view.state) ?? empty;
            const previous = key.getState(before) ?? empty;
            followFolds(view.state, current.lines);
            if (current === previous) return;
            const old = [...previous.lines.values()].map(({ host }) => host);
            const fresh = [...current.lines.values()].map(({ host }) => host);
            if (
              current.configuration !== previous.configuration ||
              old.length !== fresh.length ||
              old.some((host, index) => host !== fresh[index])
            ) {
              (current.configuration ?? previous.configuration)?.hosts.changed(fresh);
            }
          },
        };
      },
    })
);

export function setLineHosts(view: EditorView, hosts: EditorLineHosts | null): void {
  if (view.isDestroyed) return;
  const setting = hosts === null ? null : { hosts, document: view.dom.ownerDocument };
  view.dispatch(view.state.tr.setMeta(key, setting).setMeta("addToHistory", false));
}
