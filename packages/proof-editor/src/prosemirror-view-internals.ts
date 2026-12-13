import type { Mark } from "@milkdown/kit/prose/model";
import type { EditorView } from "@milkdown/kit/prose/view";
import * as proseView from "@milkdown/kit/prose/view";

interface CompositionObserver {
  forceFlush(): void;
  flush(): void;
}

// prosemirror-view 1.42.3 declares none of these view members; they exist at runtime.
interface CompositionView {
  markCursor: readonly Mark[] | null;
  readonly input: { readonly compositionID: number };
  readonly domObserver: CompositionObserver;
}

interface CompositionExports {
  __endComposition(view: EditorView): boolean | undefined;
}

// The pinned facade exports this internal at runtime but omits its declaration.
const internals = proseView as unknown as CompositionExports;
const endComposition = internals.__endComposition;

export function compositionIdOf(view: EditorView): number {
  const native = view as unknown as CompositionView;
  return native.input.compositionID;
}

export function dispatchUnderMarkCursor(
  view: EditorView,
  marks: readonly Mark[],
  dispatch: () => void
): void {
  const native = view as unknown as CompositionView;
  const previous = native.markCursor;
  native.markCursor = marks;
  try {
    dispatch();
  } finally {
    native.markCursor = previous;
  }
}

export function finishPendingCompositionInput(view: EditorView): void {
  if (view.isDestroyed) return;
  // forceFlush alone reads nothing unless a delayed flush was scheduled.
  const observer = (view as unknown as CompositionView).domObserver;
  observer.forceFlush();
  observer.flush();
  endComposition(view);
}
