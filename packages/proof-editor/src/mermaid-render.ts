import { renderProofMermaidSvg } from "proof-sdk-upstream/src/editor/plugins/mermaid-diagrams";

export function renderMermaidMarkup(source: string): string {
  return renderProofMermaidSvg(source);
}
