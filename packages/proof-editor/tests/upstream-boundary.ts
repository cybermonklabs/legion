import type { getCurrentActor, setCurrentActor } from "proof-sdk-upstream/src/editor/actor";
import type {
  agentCursorCtx,
  agentCursorPlugin,
} from "proof-sdk-upstream/src/editor/plugins/agent-cursor";
import type { arrowCommentPlugin } from "proof-sdk-upstream/src/editor/plugins/arrow-comment";
import type {
  collabCursorBuilder,
  collabSelectionBuilder,
} from "proof-sdk-upstream/src/editor/plugins/collab-cursors";
import type { findHighlightsPlugin } from "proof-sdk-upstream/src/editor/plugins/find-highlights";
import type {
  HeatMapMode,
  heatmapCtx,
  heatmapPlugin,
} from "proof-sdk-upstream/src/editor/plugins/heatmap-decorations";
import type { markPopoverPlugin } from "proof-sdk-upstream/src/editor/plugins/mark-popover";
import type { markdownLinkClickPlugin } from "proof-sdk-upstream/src/editor/plugins/markdown-link-click";
import type {
  accept,
  applyRemoteMarks,
  comment,
  deleteMark,
  getMarks,
  MarkRange,
  marksPlugins,
  reject,
  reply,
  resolve,
  StoredMark,
  setDefaultMarkdownParser,
  suggestReplace,
  unresolve,
} from "proof-sdk-upstream/src/editor/plugins/marks";
import type { renderProofMermaidSvg } from "proof-sdk-upstream/src/editor/plugins/mermaid-diagrams";
import type { placeholderPlugin } from "proof-sdk-upstream/src/editor/plugins/placeholder";
import type { suggestionsPlugins } from "proof-sdk-upstream/src/editor/plugins/suggestions";
import type { tableKeyboardPlugin } from "proof-sdk-upstream/src/editor/plugins/table-keyboard";
import type { taskCheckboxesPlugin } from "proof-sdk-upstream/src/editor/plugins/task-checkboxes";
import type {
  codeBlockExtPlugins,
  codeBlockSchemaExt,
} from "proof-sdk-upstream/src/editor/schema/code-block-ext";
import type { frontmatterSchema } from "proof-sdk-upstream/src/editor/schema/frontmatter";
import type { proofMarkPlugins } from "proof-sdk-upstream/src/editor/schema/proof-marks";
import type { generateMarkId } from "proof-sdk-upstream/src/formats/marks";
import type {
  proofMarkHandler,
  remarkProofMarks,
} from "proof-sdk-upstream/src/formats/remark-proof-marks";

import type { CreateProofEditorOptions, ProofEditorHandle } from "../src/lib";

type NotAny<T> = 0 extends 1 & T ? false : true;
type Assert<T extends true> = T;

export type UpstreamBoundaryIsTyped = [
  Assert<NotAny<typeof getCurrentActor>>,
  Assert<NotAny<typeof setCurrentActor>>,
  Assert<NotAny<typeof agentCursorCtx>>,
  Assert<NotAny<typeof agentCursorPlugin>>,
  Assert<NotAny<typeof arrowCommentPlugin>>,
  Assert<NotAny<typeof collabCursorBuilder>>,
  Assert<NotAny<typeof collabSelectionBuilder>>,
  Assert<NotAny<typeof findHighlightsPlugin>>,
  Assert<NotAny<HeatMapMode>>,
  Assert<NotAny<typeof heatmapCtx>>,
  Assert<NotAny<typeof heatmapPlugin>>,
  Assert<NotAny<typeof markPopoverPlugin>>,
  Assert<NotAny<typeof markdownLinkClickPlugin>>,
  Assert<NotAny<typeof accept>>,
  Assert<NotAny<typeof applyRemoteMarks>>,
  Assert<NotAny<typeof comment>>,
  Assert<NotAny<typeof deleteMark>>,
  Assert<NotAny<typeof getMarks>>,
  Assert<NotAny<MarkRange>>,
  Assert<NotAny<typeof marksPlugins>>,
  Assert<NotAny<typeof reject>>,
  Assert<NotAny<typeof reply>>,
  Assert<NotAny<typeof resolve>>,
  Assert<NotAny<typeof setDefaultMarkdownParser>>,
  Assert<NotAny<StoredMark>>,
  Assert<NotAny<typeof suggestReplace>>,
  Assert<NotAny<typeof unresolve>>,
  Assert<NotAny<typeof renderProofMermaidSvg>>,
  Assert<NotAny<typeof placeholderPlugin>>,
  Assert<NotAny<typeof suggestionsPlugins>>,
  Assert<NotAny<typeof tableKeyboardPlugin>>,
  Assert<NotAny<typeof taskCheckboxesPlugin>>,
  Assert<NotAny<typeof codeBlockExtPlugins>>,
  Assert<NotAny<typeof codeBlockSchemaExt>>,
  Assert<NotAny<typeof frontmatterSchema>>,
  Assert<NotAny<typeof proofMarkPlugins>>,
  Assert<NotAny<typeof generateMarkId>>,
  Assert<NotAny<typeof proofMarkHandler>>,
  Assert<NotAny<typeof remarkProofMarks>>,
  Assert<NotAny<Parameters<ProofEditorHandle["applyRemoteMarks"]>[0][string]>>,
  Assert<NotAny<NonNullable<CreateProofEditorOptions["heatMapMode"]>>>,
];

declare const handle: ProofEditorHandle;
declare const options: CreateProofEditorOptions;

export function rejectedShapes(): void {
  // @ts-expect-error a mark record's `kind` is a MarkKind, never an arbitrary string
  handle.applyRemoteMarks({ "mark-1": { kind: "replaced" } });
  // @ts-expect-error `resolved` is a boolean
  handle.applyRemoteMarks({ "mark-1": { resolved: "yes" } });
  // @ts-expect-error a heat map mode is one of four literals
  options.heatMapMode = "hiden";
  const mark: StoredMark = { kind: "replace", status: "pending" };
  // @ts-expect-error a suggestion status is pending | accepted | rejected
  mark.status = "resolved";
}
