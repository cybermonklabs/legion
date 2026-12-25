/**
 * A link around one whole image: `[![x](i.png)](https://u.com "lt")`, a README badge.
 *
 * The commonmark preset reads that as an image under a link mark, and the editor drops every mark
 * on an image (./leaf-marks.ts). Here the image keeps the link as two attributes of its own, `link`
 * and `linkTitle`, as Go's reader of the same document
 * (`packages/envoy/internal/dispatch/pmdoc/parse.go`) reads them:
 *
 * - `remarkLinkedImages` reads a link as a linked image when its label is exactly one image and
 *   its destination is not empty. Every other shape - text beside the image, white space around it,
 *   a mark between the link and the image, an empty destination - is left as it was, and its image
 *   holds no link. A mark around the link (`**[![x](i.png)](u)**`) keeps the link, and the image
 *   drops the mark as it drops every mark. It runs before the nested-link hoist
 *   (../../nested-links.ts), which splits a label that holds another link, so such a label
 *   (`[![x](i.png)<https://u.test>](u)`) is not one whole image.
 * - The image schema declares both attributes as the preset declares `title` (default `""`), and
 *   its readers use that string default for an absent link or link title.
 *   Its writer puts a link around the image when `link` is set, its title left out when empty,
 *   and writes each line feed and carriage return of the link title as `&#10;` and `&#13;`: a raw
 *   line ending would end a heading or a table row, and two would end the paragraph
 *   (`linkedImageToMarkdown`).
 * - Drawn, the `<img>` carries the link as `data-link` and `data-link-title`: the preset's drawing
 *   spreads every attribute onto the `<img>`, which has no `link` attribute. An address a text link
 *   would draw (the preset's `sanitizeLinkHref`, or a `dispatch://` address, ../../dispatch-links.ts)
 *   wraps the picture in an anchor; any other draws the picture bare, so nothing can be clicked.
 * - Read from HTML, the picture takes its link from those attributes, else from an anchor whose
 *   only child it is (a paste of a rendered README), and the link mark skips that anchor, so the
 *   picture holds no link mark. A pasted picture holds no link mark at all
 *   (`withoutImageLinkMarks`): an anchor around a picture and text links the text alone.
 *
 * The specs here are plain (`linkedImageNodeSpec`, `linkedImageLinkSpec`), and this module loads no
 * Milkdown editor package, so the headless engine takes them in place of its preset copies
 * (../../proof-schema.ts) and the live editor wraps them (../../milkdown-plugins.ts).
 */

import {
  type Attrs,
  Fragment,
  type MarkType,
  type NodeType,
  type Node as ProseMirrorNode,
  type Schema,
  Slice,
} from "@milkdown/kit/prose/model";
import type { MarkSchema, NodeSchema } from "@milkdown/kit/transformer";
import type { Options as RemarkStringifyOptions } from "remark-stringify";
import type { Processor } from "unified";
import { dispatchHrefAttribute } from "../../dispatch-links";
import { sanitizeLinkHref } from "./headless-schemas";

type MdastNode = {
  type: string;
  url?: string;
  title?: string | null;
  children?: MdastNode[];
  data?: object;
  position?: unknown;
};

/** What `remarkLinkedImages` puts in a linked image's mdast `data`, for the schema's reader. */
interface LinkedImageData {
  link?: string;
  linkTitle?: string | null;
}

/** `node` as the linked image it stands for, or undefined when it is no link around one whole
 *  image. The image takes the link's place, and its source span, which is the whole of both. */
function asLinkedImage(node: MdastNode): MdastNode | undefined {
  if (node.type !== "link" || !node.url || node.children?.length !== 1) return undefined;
  const [image] = node.children;
  if (image.type !== "image") return undefined;
  const data: LinkedImageData = { link: node.url, linkTitle: node.title ?? "" };
  return { ...image, data: { ...image.data, ...data }, position: node.position ?? image.position };
}

function readLinkedImages(node: MdastNode): void {
  const children = node.children;
  if (children === undefined) return;
  for (let index = 0; index < children.length; index += 1) {
    const image = asLinkedImage(children[index]);
    if (image === undefined) readLinkedImages(children[index]);
    else children[index] = image;
  }
}

/** The mdast node the writer puts around the link of a linked image whose link title holds a line
 *  ending: `linkedImageToMarkdown` writes its one child, that `link`. A writer that does not know
 *  it - an Ask span's own text (../../dispatch-marks.ts) - writes its children, so the link is
 *  written as that writer writes any link. */
const LINE_ENDS_TITLED_LINK = "linkedImageLink";

type Handle = NonNullable<NonNullable<RemarkStringifyOptions["handlers"]>["link"]>;

/**
 * Writes the link a `linkedImageLink` holds as remark-stringify writes a `link`, except that each
 * line feed and carriage return of its title is `&#10;` or `&#13;`. remark-stringify writes a line
 * ending in a title raw, and would escape an `&#10;` the title held as text (`\&#10;`), which
 * reads back as those five characters. The label and the destination are the link handler's own:
 * it writes the link with a one-letter title, and the title is written where that letter stands.
 * Each run between line endings uses the same escapes and its immediate neighbors: the opening
 * quote or the previous entity's semicolon, and the next entity's ampersand or the closing quote.
 * No run contains a raw line ending, so no at-break pattern can reach across those neighbors;
 * the pinned title and extension patterns need no earlier context.
 */
const writeLineEndsTitledLink: Handle = (node: MdastNode, parent, state, info) => {
  const [link] = node.children ?? [];
  if (link?.type !== "link") {
    throw new Error(`a ${LINE_ENDS_TITLED_LINK} holds no link`);
  }
  const written = state.handle({ ...link, title: "t" }, parent, state, info);
  const quote = written.at(-2) ?? "";
  if (!written.endsWith(`${quote}t${quote})`)) {
    throw new Error(`a linked image's link written as ${written} does not end in its title`);
  }
  const value = written.slice(0, -3);
  const exitLink = state.enter("link");
  const exitTitle = state.enter(quote === "'" ? "titleApostrophe" : "titleQuote");
  const runs = (link.title ?? "").split(/([\n\r])/);
  for (const [index, run] of runs.entries()) {
    if (index % 2 === 1) {
      runs[index] = run === "\n" ? "&#10;" : "&#13;";
    } else {
      runs[index] = state.safe(run, {
        after: index + 1 < runs.length ? "&" : quote,
        before: index === 0 ? quote : ";",
      });
    }
  }
  exitTitle();
  exitLink();
  return `${value}${runs.join("")}${quote})`;
};

/** The mdast-util-to-markdown extension that writes a `linkedImageLink`
 *  (`writeLineEndsTitledLink`); every other link is a `link` its own handler writes. */
const linkedImageToMarkdown = {
  handlers: {
    [LINE_ENDS_TITLED_LINK]: Object.assign(writeLineEndsTitledLink, { peek: () => "[" }),
  },
} as RemarkStringifyOptions;

/**
 * remark plugin, a step of the one parse list (../../remark-plugins.ts), right after
 * remark-inline-links (so a reference link around an image is a link already) and before the
 * nested-link hoist. Its transformer reads a linked image, and runs on parse and never on
 * `stringify`; its writer (`linkedImageToMarkdown`, registered as remark-gfm registers its own)
 * writes one, and runs on `stringify` alone, which is why the headless serializer registers the
 * step too. The live editor's one remark processor parses and writes, so it holds both.
 */
export function remarkLinkedImages(this: Processor) {
  const data = this.data();
  data.toMarkdownExtensions = [...(data.toMarkdownExtensions ?? []), linkedImageToMarkdown];
  return (tree: MdastNode) => {
    readLinkedImages(tree);
  };
}

/** Whether `element` is an anchor whose only child is a picture: the anchor of a linked image. */
function linksOnePicture(element: Element): boolean {
  const only = element.firstChild;
  return (
    element.nodeName === "A" &&
    element.hasAttribute("href") &&
    element.childNodes.length === 1 &&
    only?.nodeName === "IMG" &&
    (only as Element).hasAttribute("src")
  );
}

/** The link a drawn or pasted picture holds: its own `data-link`, else its anchor's. A link with
 *  no address is none, and takes no title, which no reader shows and no writer writes. */
function pictureLink(picture: HTMLElement): LinkedImageData {
  const own = picture.getAttribute("data-link");
  const anchor = picture.parentElement;
  const read =
    own !== null
      ? { link: own, linkTitle: picture.getAttribute("data-link-title") ?? "" }
      : anchor !== null && linksOnePicture(anchor)
        ? { link: anchor.getAttribute("href") ?? "", linkTitle: anchor.getAttribute("title") ?? "" }
        : undefined;
  return read?.link ? read : {};
}

/**
 * The attributes of the anchor `image` is drawn inside, which a text link's anchor would have: the
 * address the preset's `sanitizeLinkHref` keeps, or a `dispatch://` address carried for the host
 * (../../dispatch-links.ts), and the link title. Undefined for an image no link holds, and for an
 * address no text link would draw: the picture is drawn bare, so nothing can be clicked.
 */
export function linkedImageAnchor(
  image: ProseMirrorNode
): Readonly<Record<string, string | null>> | undefined {
  const { link, linkTitle } = image.attrs;
  if (!link) return undefined;
  const href = sanitizeLinkHref(link);
  const dispatch = dispatchHrefAttribute(link);
  if (href === "" && !("data-dispatch-href" in dispatch)) return undefined;
  return { href, title: linkTitle || null, ...dispatch };
}

/**
 * `image`, the preset's image spec, with the image's `link` and `linkTitle`. `attrsOf` gives the
 * attributes the drawing spreads on every picture: the preset's `imageAttr` in the live editor,
 * none in the headless engine, which sets no attribute context.
 */
export function linkedImageNodeSpec(
  image: NodeSchema,
  attrsOf: (node: ProseMirrorNode) => Attrs = () => ({})
): NodeSchema {
  return {
    ...image,
    attrs: {
      ...image.attrs,
      link: { default: "", validate: "string" },
      linkTitle: { default: "", validate: "string" },
    },
    parseDOM: image.parseDOM?.map((rule) => ({
      ...rule,
      getAttrs: (picture: HTMLElement) => {
        const attrs = rule.getAttrs === undefined ? {} : rule.getAttrs(picture);
        return attrs === false ? false : { ...attrs, ...pictureLink(picture) };
      },
    })),
    toDOM: (node) => {
      const { src, alt, title, link, linkTitle } = node.attrs;
      const picture = [
        "img",
        {
          ...attrsOf(node),
          src,
          alt,
          title,
          "data-link": link || null,
          "data-link-title": (link && linkTitle) || null,
        },
      ] as const;
      const anchor = linkedImageAnchor(node);
      return anchor === undefined ? picture : ["a", anchor, picture];
    },
    parseMarkdown: {
      match: image.parseMarkdown.match,
      runner: (state, node, type) => {
        const { link, linkTitle } = (node.data ?? {}) as LinkedImageData;
        state.addNode(type, {
          src: node.url,
          alt: node.alt,
          title: node.title,
          link: link ?? "",
          linkTitle: linkTitle ?? "",
        });
      },
    },
    toMarkdown: {
      match: image.toMarkdown.match,
      runner: (state, node) => {
        const { link, linkTitle } = node.attrs;
        if (!link) {
          image.toMarkdown.runner(state, node);
          return;
        }
        const lineEnds = /[\n\r]/.test(linkTitle ?? "");
        if (lineEnds) state.openNode(LINE_ENDS_TITLED_LINK);
        state.openNode(
          "link",
          undefined,
          linkTitle ? { url: link, title: linkTitle } : { url: link }
        );
        image.toMarkdown.runner(state, node);
        state.closeNode();
        if (lineEnds) state.closeNode();
      },
    },
  };
}

/** `link`, the preset's link mark spec, whose `a[href]` rule skips a linked image's anchor: the
 *  picture takes its link. */
export function linkedImageLinkSpec(link: MarkSchema): MarkSchema {
  return {
    ...link,
    parseDOM: link.parseDOM?.map((rule) =>
      "tag" in rule && rule.tag === "a[href]"
        ? {
            ...rule,
            getAttrs: (anchor: HTMLElement) =>
              linksOnePicture(anchor) ? false : (rule.getAttrs?.(anchor) ?? null),
          }
        : rule
    ),
  };
}

/** `fragment` with no link mark on any image in it; the same fragment when none holds one. */
function imagesWithoutLinkMarks(fragment: Fragment, image: NodeType, link: MarkType): Fragment {
  let children: ProseMirrorNode[] | null = null;
  for (let index = 0; index < fragment.childCount; index += 1) {
    const child = fragment.child(index);
    let next = child;
    if (child.type === image) {
      if (link.isInSet(child.marks)) next = child.mark(link.removeFromSet(child.marks));
    } else if (child.childCount > 0) {
      const content = imagesWithoutLinkMarks(child.content, image, link);
      if (content !== child.content) next = child.copy(content);
    }
    if (next !== child && children === null) {
      children = [];
      for (let earlier = 0; earlier < index; earlier += 1) children.push(fragment.child(earlier));
    }
    children?.push(next);
  }
  return children === null ? fragment : Fragment.fromArray(children);
}

/**
 * `slice`, pasted or dropped into a document of `schema`, with no link mark on any picture. The
 * link mark's rule reads an anchor around a picture and text over all of it, the picture with it;
 * that picture's link is no attribute of its own, so it holds none, and the anchor links the text
 * alone. Every other mark a picture holds is kept, a reader's comment or ask among them.
 */
export function withoutImageLinkMarks(slice: Slice, schema: Schema): Slice {
  const { image } = schema.nodes;
  const { link } = schema.marks;
  if (image === undefined || link === undefined) return slice;
  const content = imagesWithoutLinkMarks(slice.content, image, link);
  return content === slice.content ? slice : new Slice(content, slice.openStart, slice.openEnd);
}
