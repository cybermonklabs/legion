import type { EditorView } from "@milkdown/kit/prose/view";

/**
 * Where each view's selection bar stands (`./dispatch-action-bar.ts`): beside the editable, in the
 * box the editable stands in, unless the host names another element (`setActionBarHost`).
 *
 * Why a host names one. A host that opens a modal dialog over the document makes everything
 * outside the dialog inert and hides it from assistive technology, the bar with it, while the
 * reader's selection, and the bar's offer to act on it, still stand. Such a host puts the bar in
 * an element inside the dialog while the dialog is open, and takes it back as the dialog closes.
 * The editor and its editable stay where they are: only the bar moves, the same element each time.
 *
 * Why the view keeps the host rather than the bar. A change of the editor's plugin set destroys the
 * bar's controller and builds a new one with a bar of its own (`./view-container.ts` says when),
 * and that bar stands in the host the view keeps.
 *
 * The bar is `position: fixed`, so the element a host names must be no containing block of a fixed
 * descendant, and no ancestor of it inside the page either (no `transform`, `filter`, `contain` or
 * `container-type`): the bar then stands where it would stand beside the editable.
 */

/** The element each view's bar stands in, where its host named one. */
const hosts = new WeakMap<EditorView, HTMLElement>();

/** The bars placed for each view: its controller's, and for the moment a rebuild takes, the bar of
 *  the controller it replaces. */
const placed = new WeakMap<EditorView, Set<HTMLElement>>();

/** The place each bar left beside the editable for a host, held by an empty comment node, so the
 *  bar goes back to that very place, before any control added after it meanwhile. */
const places = new WeakMap<HTMLElement, Comment>();

/** Where `view`'s bar stands while its host names no element: the box the editable stands in. Both
 *  the first placing of a bar and its return read it, so the two never part. */
function besideTheEditable(view: EditorView): HTMLElement {
  return view.dom.parentElement ?? view.dom.ownerDocument.body;
}

function moveBar(view: EditorView, bar: HTMLElement, host: HTMLElement | null): void {
  const home = besideTheEditable(view);
  if (host !== null) {
    if (bar.parentNode === host) return;
    if (bar.parentNode === home) {
      const place = bar.ownerDocument.createComment("");
      bar.replaceWith(place);
      places.set(bar, place);
    }
    host.append(bar);
    return;
  }
  if (bar.parentNode === home) return;
  const place = places.get(bar);
  places.delete(bar);
  if (place?.parentNode === home) {
    place.replaceWith(bar);
    return;
  }
  place?.remove();
  home.append(bar);
}

/**
 * Puts `bar`, the bar of a controller of `view`, where the view's bar stands: in the element the
 * host last named (`setActionBarHost`), else beside the editable. Answers what takes this bar out
 * again, which leaves every other bar of the view where it is.
 */
export function placeActionBar(view: EditorView, bar: HTMLElement): () => void {
  let bars = placed.get(view);
  if (bars === undefined) {
    bars = new Set();
    placed.set(view, bars);
  }
  bars.add(bar);
  // Reserve the ordinary constructor's place even when this controller is born hosted. Other
  // plugin views may append controls after it before the host releases. `appendChild`, as the
  // copied constructor called it, so a host's DOM double that implements only that still works.
  besideTheEditable(view).appendChild(bar);
  const host = hosts.get(view);
  if (host !== undefined) moveBar(view, bar, host);
  const own = bars;
  return () => {
    own.delete(bar);
    places.get(bar)?.remove();
    places.delete(bar);
    bar.remove();
  };
}

/**
 * Puts the bar of `view` in `host`, and every bar a later controller of the view builds, at once;
 * `null` puts it back beside the editable, in the place it left there. Nothing else moves.
 */
export function setActionBarHost(view: EditorView, host: HTMLElement | null): void {
  if (host === null) hosts.delete(view);
  else hosts.set(view, host);
  for (const bar of placed.get(view) ?? []) moveBar(view, bar, host);
}
