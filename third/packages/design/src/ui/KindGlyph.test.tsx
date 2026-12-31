import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { KIND_GLYPH_NAMES, KindGlyph } from "./KindGlyph";

test.each([...KIND_GLYPH_NAMES])(
  "the %s glyph is a shape in the text colour, not a character",
  (kind) => {
    const { container } = render(<KindGlyph kind={kind} />);
    expect(container.textContent).toBe("");
    const svg = container.querySelector("svg");
    expect(svg?.getAttribute("aria-hidden")).toBe("true");
    expect(svg?.getAttribute("fill")).toBe("currentColor");
    expect(svg?.querySelector("path")?.getAttribute("d")).toStartWith("M");
  }
);

test("each kind draws its own shape", () => {
  const shapes = KIND_GLYPH_NAMES.map(
    (kind) =>
      render(<KindGlyph kind={kind} />)
        .container.querySelector("path")
        ?.getAttribute("d") ?? ""
  );
  expect(new Set(shapes).size).toBe(KIND_GLYPH_NAMES.length);
});
