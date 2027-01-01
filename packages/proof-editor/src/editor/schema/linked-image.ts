import {
  type Attrs,
  DOMParser,
  Fragment,
  type MarkType,
  type NodeType,
  type Node as ProseMirrorNode,
  type Schema,
  Slice,
  type TagParseRule,
} from "@milkdown/kit/prose/model";
import type { MarkSchema, NodeSchema } from "@milkdown/kit/transformer";
import type { Options as RemarkStringifyOptions } from "remark-stringify";
import type { Processor } from "unified";
import { dispatchHrefAttribute } from "../../dispatch-links";
import { sanitizeLinkHref } from "./headless-schemas";
import { withChildren } from "./leaf-marks";

type MdastNode = {
  type: string;
  url?: string;
  title?: string | null;
  children?: MdastNode[];
  data?: object;
  position?: unknown;
};

interface LinkedImageData {
  link?: string;
  linkTitle?: string | null;
}

function writableAddress(address: string): boolean {
  for (let index = 0; index < address.length; index += 1) {
    const code = address.charCodeAt(index);
    if (code < 9 || code === 11 || (code > 13 && code < 32) || code === 127) return false;
  }
  return address !== "";
}

function asLinkedImage(node: MdastNode): MdastNode | undefined {
  if (node.type !== "link" || node.children?.length !== 1) return undefined;
  if (node.url === undefined || !writableAddress(node.url)) return undefined;
  const [image] = node.children;
  if (image.type !== "image") return undefined;
  const data: LinkedImageData = { link: node.url, linkTitle: node.title };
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

const LINE_ENDS_TITLED_LINK = "linkedImageLink";

type Handle = NonNullable<NonNullable<RemarkStringifyOptions["handlers"]>["link"]>;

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

const linkedImageToMarkdown = {
  handlers: {
    [LINE_ENDS_TITLED_LINK]: Object.assign(writeLineEndsTitledLink, { peek: () => "[" }),
  },
} as RemarkStringifyOptions;

export function remarkLinkedImages(this: Processor) {
  const data = this.data();
  data.toMarkdownExtensions = [...(data.toMarkdownExtensions ?? []), linkedImageToMarkdown];
  return (tree: MdastNode) => {
    readLinkedImages(tree);
  };
}

// The host draws a Dispatch picture inside an element that names it: a span within the picture's
// link, or an anchor of the host's own where the picture has no link. Pasted HTML can come from
// any page, so only a dispatch:// address makes an element such a one.
function drawnAddress(element: Element): string | undefined {
  return (
    dispatchAddress(element, "data-dispatch-picture") ??
    dispatchAddress(element, "data-dispatch-doc-picture")
  );
}

function dispatchAddress(element: Element, attribute: string): string | undefined {
  const address = element.getAttribute(attribute);
  return address?.startsWith("dispatch://") ? address : undefined;
}

// A copy out of Chromium holds, right after a picture that did not load, the browser's own drawing
// of it: a line break, a picture with no address, and the picture's alternative text, or its title
// where it has none. Pasted HTML can come from any page, so only that whole shape is the drawing.
function drawsMissingPicture(element: Element): boolean {
  if (element.nodeName !== "SPAN" || element.id !== "alttext-container") return false;
  const before = element.previousSibling;
  if (before?.nodeName !== "IMG") return false;
  const picture = before as Element;
  if (!picture.hasAttribute("src")) return false;
  const parts = Array.from(element.children).filter(
    (part) =>
      part.nodeName !== "BR" &&
      !(part.nodeName === "IMG" && part.id === "alttext-image" && !part.hasAttribute("src"))
  );
  const words = collapsed(picture.getAttribute("alt") ?? picture.getAttribute("title") ?? "");
  return (
    parts.length === 1 &&
    parts[0].nodeName === "SPAN" &&
    parts[0].id === "alttext" &&
    parts[0].childElementCount === 0 &&
    collapsed(parts[0].textContent ?? "") === words &&
    collapsed(element.textContent ?? "") === words
  );
}

function collapsed(words: string): string {
  return words.replace(/\s+/g, " ").trim();
}

const missingPictureRule: TagParseRule = {
  tag: "span#alttext-container",
  priority: 60,
  ignore: true,
  getAttrs: (element) => (drawsMissingPicture(element) ? null : false),
};

function onlyPicture(element: Element): Element | undefined {
  const last = element.lastElementChild;
  const drawings = last !== null && drawsMissingPicture(last) ? 1 : 0;
  const only = element.childNodes.length - drawings === 1 ? element.firstElementChild : null;
  if (only?.nodeName === "IMG" && only.hasAttribute("src")) return only;
  return only !== null && drawnAddress(only) !== undefined ? onlyPicture(only) : undefined;
}

function linksOnePicture(element: Element): boolean {
  return (
    element.nodeName === "A" && element.hasAttribute("href") && onlyPicture(element) !== undefined
  );
}

function drawnPicture(picture: Element): Element | undefined {
  const drawn = picture.parentElement;
  return drawn !== null && drawnAddress(drawn) !== undefined && onlyPicture(drawn) === picture
    ? drawn
    : undefined;
}

function drawnAttributes(picture: Element): Attrs {
  const drawn = drawnPicture(picture);
  if (drawn === undefined) return {};
  const title = drawn.getAttribute("data-picture-title");
  return { src: drawnAddress(drawn), ...(title ? { title } : {}) };
}

function sameAddress(one: string, other: string): boolean {
  const resolved = (address: string) =>
    URL.canParse(address, window.location.href)
      ? new URL(address, window.location.href).href
      : address;
  return resolved(one) === resolved(other);
}

// Editor copies keep unresolved references; comment copies make their resolved paths absolute.
function anchorLink(anchor: Element, nativePath: NativeLinkPath | undefined): string {
  const href = anchor.getAttribute("href") ?? "";
  const reference = dispatchAddress(anchor, "data-dispatch-href");
  const drawn = reference === undefined ? undefined : drawnAnchor(reference, null, nativePath);
  return reference !== undefined && drawn !== undefined && sameAddress(drawn.href ?? "", href)
    ? reference
    : href;
}

// Pasted HTML can come from any page, so a picture gets the link its reader could follow: the
// anchor's own. Its data-link counts only where it stands for a link the editor draws no anchor
// for.
function pictureLink(picture: Element, nativePath: NativeLinkPath | undefined): LinkedImageData {
  const anchor = (drawnPicture(picture) ?? picture).parentElement?.closest("a[href]") ?? null;
  if (anchor !== null) {
    const link = linksOnePicture(anchor) ? anchorLink(anchor, nativePath) : "";
    return writableAddress(link) ? { link, linkTitle: anchor.getAttribute("title") || null } : {};
  }
  const link = picture.getAttribute("data-link") ?? "";
  return writableAddress(link) && drawnAnchor(link, null) === undefined
    ? { link, linkTitle: picture.getAttribute("data-link-title") || null }
    : {};
}

const NO_LINK = { link: null, linkTitle: null };

export function withoutImageLinks(node: ProseMirrorNode): ProseMirrorNode {
  if (node.type.name !== "image") return withChildren(node, (child) => withoutImageLinks(child));
  return node.attrs.link || node.attrs.linkTitle
    ? node.type.create({ ...node.attrs, ...NO_LINK }, null, node.marks)
    : node;
}

export function withoutImageLinkRules(parser: DOMParser): DOMParser {
  const rules = parser.rules.map((rule) => {
    if (rule.tag === undefined || rule.node !== "image") return rule;
    const { getAttrs } = rule;
    const unlinked: TagParseRule = {
      ...rule,
      getAttrs: (element) => {
        const attrs = getAttrs?.(element);
        return attrs === false ? false : { ...rule.attrs, ...attrs, ...NO_LINK };
      },
    };
    return unlinked;
  });
  return new DOMParser(parser.schema, rules);
}

export type NativeLinkPath = (reference: string) => string | undefined;

export function linkedImageAnchor(
  image: ProseMirrorNode,
  nativePath?: NativeLinkPath
): Readonly<Record<string, string | null>> | undefined {
  const { link, linkTitle } = image.attrs;
  return drawnAnchor(link, linkTitle, nativePath);
}

function drawnAnchor(
  link: string | null,
  linkTitle: string | null,
  nativePath?: NativeLinkPath
): Readonly<Record<string, string | null>> | undefined {
  if (!link) return undefined;
  const href = sanitizeLinkHref(link);
  const dispatch = dispatchHrefAttribute(link);
  const reference = dispatch["data-dispatch-href"];
  if (href === "" && reference === undefined) return undefined;
  const path = reference === undefined ? undefined : nativePath?.(reference);
  return { href: path ?? href, title: linkTitle || null, ...dispatch };
}

export function linkedImageNodeSpec(
  image: NodeSchema,
  attrsOf: (node: ProseMirrorNode) => Attrs = () => ({}),
  nativePath?: NativeLinkPath
): NodeSchema {
  return {
    ...image,
    attrs: {
      ...image.attrs,
      link: { default: null, validate: "string|null" },
      linkTitle: { default: null, validate: "string|null" },
    },
    parseDOM: [
      missingPictureRule,
      ...(image.parseDOM ?? []).map((rule) => ({
        ...rule,
        getAttrs: (picture: HTMLElement) => {
          const attrs = rule.getAttrs === undefined ? {} : rule.getAttrs(picture);
          return attrs === false
            ? false
            : { ...attrs, ...drawnAttributes(picture), ...pictureLink(picture, nativePath) };
        },
      })),
    ],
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
      const anchor = linkedImageAnchor(node, nativePath);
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
          link: link || null,
          linkTitle: linkTitle || null,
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

export function linkedImageLinkSpec(link: MarkSchema): MarkSchema {
  return {
    ...link,
    parseDOM: link.parseDOM?.map((rule) =>
      "tag" in rule && rule.tag?.startsWith("a[")
        ? {
            ...rule,
            getAttrs: (anchor: HTMLElement) =>
              linksOnePicture(anchor) ? false : (rule.getAttrs?.(anchor) ?? null),
          }
        : rule
    ),
  };
}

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

export function withoutImageLinkMarks(slice: Slice, schema: Schema): Slice {
  const { image } = schema.nodes;
  const { link } = schema.marks;
  if (image === undefined || link === undefined) return slice;
  const content = imagesWithoutLinkMarks(slice.content, image, link);
  return content === slice.content ? slice : new Slice(content, slice.openStart, slice.openEnd);
}
