import type {
  BlockOffset,
  DocumentJSON,
  DocumentMarkJSON,
  TextCounts,
} from "@legion/contracts/dispatch-editor-text";

export interface EditRequest {
  readonly op: "edit document" | "find blocks";
  readonly changes: readonly [Change, ...Change[]];
  readonly given: readonly Given[];
  readonly blockCount: number;
  readonly footnotes: readonly string[];
  readonly freshIds: readonly string[];
  readonly heldIds: Readonly<Record<string, number>>;
  readonly words: readonly string[];
  readonly limits: { readonly elements: number; readonly cells: number };
}

export type Change = AgentChange | AcceptChange | RejectChange;

export interface AgentChange {
  readonly op: string;
  readonly find?: string;
  readonly with?: string;
  readonly occurrence?: number;
  readonly markdown?: string;
  readonly after?: string;
  readonly before?: string;
  readonly into?: string;
  readonly block?: string;
  readonly index?: string;
  readonly type?: string;
  readonly attributes?: Readonly<Record<string, unknown>>;
}

export interface AcceptChange {
  readonly op: "accept";
  readonly at: readonly [Span];
  readonly mark?: string;
  readonly with?: string;
}

export interface RejectChange {
  readonly op: "reject";
  readonly at: readonly [Span, ...Span[]];
}

export type BlockPath = readonly [number, ...number[]];

export interface Place {
  readonly block: BlockPath;
  readonly offset: number;
}

export interface Span {
  readonly from: Place;
  readonly to: Place;
}

export interface Unit {
  readonly at: number;
  readonly node: DocumentJSON;
  readonly markdown?: string;
}

export interface Holder {
  readonly at: number;
  readonly around: DocumentJSON;
}

export type Given = GivenBlock | GivenPart | GivenStretch;

export interface GivenBlock {
  readonly is: "block";
  readonly unit: Unit;
}

export interface GivenPart {
  readonly is: "part";
  readonly of: readonly [Holder, ...Holder[]];
  readonly count: number;
  readonly children: readonly [Unit, ...Unit[]];
}

export interface GivenStretch {
  readonly is: "stretch";
  readonly of: readonly [Holder, ...Holder[]];
  readonly from: number;
  readonly content: readonly DocumentJSON[];
  readonly markdown: string;
  readonly inside: Inside;
}

export interface Inside {
  readonly starts: boolean;
  readonly ends: boolean;
  readonly nested: boolean;
  readonly cell: boolean;
  readonly signs: readonly string[];
  readonly marks: readonly string[];
}

export type EditAnswer = MissingAnswer | RefusedAnswer | SettledAnswer | FoundAnswer;

export interface MissingAnswer {
  readonly is: "missing";
  readonly needs: readonly [Need, ...Need[]];
}

export interface RefusedAnswer {
  readonly is: "refused";
  readonly steps: readonly Step[];
  readonly refused: Refused;
}

export interface SettledAnswer {
  readonly is: "settled";
  readonly steps: readonly Step[];
  readonly settled: readonly Written[];
}

export interface FoundAnswer {
  readonly is: "found";
  readonly blocks: readonly (string | null)[];
}

export type Need =
  | { readonly is: "blocks"; readonly at: readonly number[] }
  | { readonly is: "blocks with words"; readonly words: readonly string[] }
  | { readonly is: "count of ids"; readonly ids: readonly string[] }
  | { readonly is: "fresh ids"; readonly count: number }
  | { readonly is: "document" };

export interface Step {
  readonly guard: Guard;
  readonly deleted?: { readonly block?: string; readonly held: readonly string[] };
  readonly read?: readonly DocumentJSON[];
  readonly put: readonly Put[];
}

export interface Guard {
  readonly quoteBlock?: string;
  readonly removes?: readonly number[];
  readonly rewrites?: string;
}

export type Where =
  | { readonly is: "blocks"; readonly from: number; readonly to: number }
  | {
      readonly is: "children";
      readonly of: BlockPath;
      readonly from: number;
      readonly to: number;
    }
  | {
      readonly is: "content";
      readonly of: BlockPath;
      readonly from: number;
      readonly to: number;
    };

export interface Put {
  readonly where: Where;
  readonly nodes: readonly DocumentJSON[];
}

export interface Written {
  readonly put: Put;
  readonly markdown: string;
  readonly starts: readonly number[];
  readonly offsets: readonly BlockOffset[];
  readonly grew: TextCounts;
  readonly same: boolean;
}

export interface Refused {
  readonly change: number;
  readonly guard?: Guard;
  readonly read?: readonly DocumentJSON[];
  readonly refusal: Refusal;
}

export type WrappedError =
  | "target not found"
  | "target spans textblocks"
  | "table row exceeds table width"
  | "document too large to store"
  | "markdown is not a Proof document"
  | "outside Proof schema";

export interface Cause {
  readonly wraps: WrappedError;
  readonly message: string;
}

export interface Candidate extends Span {
  readonly context: string;
}

export interface CutSpan {
  readonly mark: DocumentMarkJSON;
  readonly text: string;
  readonly at: Span;
}

export type Crossing =
  | "edge"
  | "edge on space"
  | "split on space"
  | "another link"
  | "another link alone"
  | "removed link"
  | "link written as its text";

export interface NamedFind {
  readonly quote: string;
  readonly occurrence?: number;
}

export type Refusal =
  | ({ readonly kind: "error" } & Cause)
  | {
      readonly kind: "invalid op";
      readonly field: string;
      readonly reason: string;
      readonly cause?: Cause;
    }
  | {
      readonly kind: "block not found";
      readonly block: string;
      readonly op: string;
      readonly field: string;
      readonly quote: string;
      readonly current: string;
    }
  | {
      readonly kind: "heading not found";
      readonly title: string;
      readonly nearest: readonly string[];
    }
  | {
      readonly kind: "quote not found";
      readonly quote: string;
      readonly nearest: readonly string[];
      readonly matches: number;
      readonly cells: readonly string[];
      readonly field: string;
    }
  | {
      readonly kind: "anchor ambiguous";
      readonly names: "heading anchor" | "quote";
      readonly target: string;
      readonly candidates: readonly Candidate[];
    }
  | {
      readonly kind: "quote spans blocks";
      readonly quote: string;
      readonly cells: readonly string[];
      readonly field: string;
    }
  | {
      readonly kind: "find crosses span";
      readonly quote: string;
      readonly span: CutSpan;
      readonly crossing: Crossing;
      readonly cut: readonly CutSpan[];
      readonly own?: NamedFind;
      readonly ownSpellsMarkup: boolean;
      readonly another?: CutSpan;
      readonly blocked?: CutSpan;
      readonly blocking?: Crossing;
      readonly kept: readonly string[];
      readonly writes: boolean;
    }
  | {
      readonly kind: "insert does not fit";
      readonly op: "insert" | "move";
      readonly field: string;
      readonly anchor: string;
      readonly holder: NamedBlock;
      readonly rule: string;
      readonly broken: string;
      readonly reading?: NamedBlock;
      readonly outer?: NamedBlock;
      readonly standsInside?: string;
      readonly ahead?: RefusedAnswer | SettledAnswer;
      readonly outside?: RefusedAnswer | SettledAnswer;
    };

export interface NamedBlock {
  readonly type: string;
  readonly id: string;
}
