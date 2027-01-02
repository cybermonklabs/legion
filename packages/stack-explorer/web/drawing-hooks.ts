export type DrawingMark = "added" | "removed" | "changed";

export const drawingHooks: {
  boxBadges: (id: string, open: boolean) => string[];
  boxMark: (id: string) => DrawingMark | null;
  lineMark: (key: string, rowIds?: readonly string[]) => DrawingMark | null;
} = {
  boxBadges: () => [],
  boxMark: () => null,
  lineMark: () => null,
};
