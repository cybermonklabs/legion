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

interface LinkedImageData {
  link?: string;
  linkTitle?: string | null;
}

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
