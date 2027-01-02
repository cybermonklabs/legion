import type { Selection } from "@milkdown/kit/prose/state";

const CELLS_APART =
  "This comment can quote only cells that stand side by side in one row. Select the cells of one row, or one cell.";

export function createCellsApartNotice(bar: HTMLElement) {
  let shown: { readonly element: HTMLElement; readonly selection: Selection } | null = null;

  const hide = (): void => {
    shown?.element.remove();
    shown = null;
  };

  return {
    show(selection: Selection): void {
      hide();
      const element = document.createElement("div");
      element.setAttribute("role", "status");
      element.textContent = CELLS_APART;
      bar.appendChild(element);
      shown = { element, selection };
    },
    keepOnlyFor(selection: Selection | null): void {
      if (shown && !(selection && shown.selection.eq(selection))) hide();
    },
  };
}
