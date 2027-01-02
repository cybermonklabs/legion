import type { Cite } from "./model";

export type Phrase = { one?: string; many?: string };

type AcceptedRoomRect = { x: number; y: number; w: number; h: number };
export interface AcceptedRoomGrid {
  width: number;
  height: number;
  frame: AcceptedRoomRect | null;
  cards: Record<string, AcceptedRoomRect>;
  lines: Record<
    string,
    { points: [number, number][]; label: AcceptedRoomRect | null; rows: string[] }
  >;
}

export interface PageWords {
  format: "stack-page-words/1";
  closureKinds?: string[];
  otherImageWords?: { summary: string; short: string };
  title?: string;
  privacyBanner?: string;
  foldWords?: { name: string; and: string; more: string };
  openLargestTopPart?: boolean;
  viewEdges?: Record<string, "top" | "right" | "bottom" | "left">;
  viewGrid?: Record<string, string[][]>;
  acceptedRoomsFile?: string;
  acceptedRooms?: { commit: string; grouping: string; rooms: Record<string, AcceptedRoomGrid> };
  stackSlots?: Record<string, { u: number; v: number; du: number; dv: number }>;
  viewVisibleRows?: Record<string, string[]>;
  referenceArea?: { width: number; height: number };
  viewReferenceAreas?: Record<string, { width: number; height: number }>;
  quietTopOnlyKinds?: string[];
  holdsByNoun?: boolean;
  quietKeepOne?: boolean;
  quietKeptBoxLine?: string;
  roomQuiet?: Record<string, Record<string, string>>;
  quietCountLine?: { one: string; many: string; kinds?: Record<string, string> };
  pairWordsByAgent?: boolean;
  rowLineWords?: boolean;
  foldNames?: boolean;
  nodeNotes?: Record<string, string>;
  systemSummary?: string;
  partnerCountWords?: Record<string, [string, string]>;
  frameEndNote?: string;
  viewPartNouns?: Record<string, string>;
  viewKindNames?: Record<string, string>;
  viewFrameLabels?: Record<string, string>;
  knownMissing?: string[];
  heldConnectionNotes?: (string | { title: string; entries: string[] })[];
  drawnRule?: string;
  labelsDrawnRule?: string;
  heldNoun?: string;
  heldKindNouns?: Record<string, { one: string; many: string }>;
  heldReasons?: Record<string, string>;
  drawLimit?: number;
  firstRoom?: string;
  outsideKinds?: string[];
  outsideRequestKinds?: string[];
  outsideBoxUses?: Record<string, string[]>;
  outsideHostWords?: Record<
    string,
    { name?: string; purpose: string; showWhenHeld?: boolean; heldNote?: string }
  >;
  partnerGroupKinds?: string[];
  countNouns?: Record<string, string>;
  checkNames?: Record<string, string>;
  gateFieldNames?: Record<string, string>;
  corePinKinds?: string[];
  signalNotes?: Record<string, { text: string; sources: Cite[] }>;
  codeNotes?: { file: string; from: number; to: number; text: string; sources: Cite[] }[];
  quietNames?: Record<string, string>;
  quietOnlyBoxLine?: string;
  programKinds?: string[];
  programLinkKind?: string;
  crateKinds?: string[];
  programMembers?: Record<string, string[]>;
  threadKinds?: string[];
  callKinds?: string[];
  faultKinds?: string[];
  faultStopKinds?: string[];
  frameKinds?: string[];
  directedKinds?: string[];
  undirectedKinds?: string[];
  directionNotes?: Record<string, string>;
  arrowKey?: string;
  pictureNotice?: string;
  boxLines?: Record<string, string>;
  boxChildCounts?: Record<string, { kinds: string[]; one: string; many: string }>;
  labelLastKinds?: string[];
  nodeWords?: Record<string, string>;
  words?: Record<string, string>;
  kindNotes?: Record<string, string>;
  labelsKindNote?: string;
  rowNotes?: Record<string, string>;
  boxNotes?: Record<string, { self: string; holder?: string }>;
  faultWords?: Record<string, { from?: string; to?: string; line?: string }>;
  faultPartNames?: Record<string, string>;
  say?: Record<string, Phrase>;
  line?: Record<string, Phrase>;
  pairWords?: Record<
    string,
    { rowIds: string[]; label: string; panel: string; missingLink?: string; evidence?: Cite[] }
  >;
  groupWords?: Record<string, [string, string]>;
  aboutAdd?: { name: string; say: string }[];
  aboutOmitPrefixes?: string[];
  setAsideExample?: string;
  notes?: [string, string][];
  divisionWords?: [string, string][];
  divisionParents?: Record<string, Record<string, string | null>>;
  sourceAllow?: ("issue IDs" | "agent names" | "model names")[];
  sourcePublicPaths?: Record<string, string[]>;
  sourceRedact?: ("issue IDs" | "local paths")[];
}

export const defaultFoldWords: NonNullable<PageWords["foldWords"]> = {
  name: "{count} with no line in this view: {names}",
  and: "{names} and {last}",
  more: "{names} and {n} more",
};
