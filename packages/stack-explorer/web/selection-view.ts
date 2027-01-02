import type { Point, Rect } from "./view-layout";

interface SelectionCard {
  id: string;
  h: number;
}
interface SelectionSection {
  id: string;
  name: string;
  cards: readonly SelectionCard[];
}
interface SelectionViewInput {
  width: number;
  height: number;
  room: string | null;
  children: readonly SelectionCard[];
  minimumWidth: number;
  insideGroup: string | null;
  frameEndpoint: boolean;
  sections: readonly SelectionSection[];
  headingHeight: number;
}
interface SelectionViewLayout {
  width: number;
  height: number;
  cards: Map<string, Rect>;
  frame: Rect | null;
  sections: Map<string, Rect>;
  room: string | null;
}
interface SelectionLink {
  key: string;
  from: string;
  to: string;
  labelWidth: number;
  labelHeight: number;
}

const maxLinks = 12;
const clearance = 8;
const margin = 12;
const gutter = 56;
const preferredCardWidth = 176;
const minimumCardWidth = 124;
const maximumCardWidth = 280;
const sectionHeight = (width: number) => (width < 160 ? 44 : 30);
const labelLead = 31;

export function selectionViewDimensions(width: number, minimumWidth: number) {
  const minimum = Math.max(minimumCardWidth, minimumWidth);
  const preferred = Math.max(preferredCardWidth, minimum);
  const canvasWidth = Math.max(width, 2 * margin + 2 * gutter + minimum);
  const columns = Math.max(
    1,
    Math.floor((canvasWidth - 2 * margin - gutter) / (preferred + gutter))
  );
  const cardWidth = Math.min(
    Math.max(maximumCardWidth, minimum),
    Math.floor((canvasWidth - 2 * margin - (columns + 1) * gutter) / columns)
  );
  return { width: canvasWidth, columns, cardWidth, frameWidth: canvasWidth - 2 * margin };
}

export function layoutSelectionView({
  width,
  height,
  room,
  children,
  minimumWidth,
  insideGroup,
  frameEndpoint,
  sections,
  headingHeight,
}: SelectionViewInput): SelectionViewLayout {
  const dimensions = selectionViewDimensions(width, minimumWidth);
  const { columns, cardWidth, frameWidth } = dimensions;
  const rowGap = labelLead + (columns - 1) * clearance + clearance;
  const gridWidth = columns * cardWidth + (columns - 1) * gutter;
  const gridLeft = (dimensions.width - gridWidth) / 2;
  const cards = new Map<string, Rect>(),
    headings = new Map<string, Rect>();
  type GridItem = SelectionCard & { heading?: boolean };
  const heading = (id: string): GridItem => ({ id, h: sectionHeight(cardWidth), heading: true });
  const gridRows = (items: readonly GridItem[]) =>
    Array.from({ length: Math.ceil(items.length / columns) }, (_, row) =>
      items.slice(row * columns, (row + 1) * columns)
    );
  function placeRows(rows: readonly (readonly (GridItem | undefined)[])[], top: number) {
    let y = top;
    for (const row of rows) {
      let rowHeight = 0;
      for (const [col, item] of row.entries()) {
        if (!item) continue;
        const x = gridLeft + col * (cardWidth + gutter);
        (item.heading ? headings : cards).set(item.id, { x, y, w: cardWidth, h: item.h });
        rowHeight = Math.max(rowHeight, item.h);
      }
      y += rowHeight + rowGap;
    }
    return rows.length ? y - rowGap : top;
  }
  const top = room ? margin + headingHeight + rowGap : margin + rowGap;
  const rows = gridRows(children);
  if (insideGroup) rows.push([heading(insideGroup)]);
  let bottom = placeRows(rows, top);
  const frame = room
    ? {
        x: margin,
        y: margin,
        w: frameWidth,
        h: bottom - margin + (frameEndpoint ? labelLead + clearance : 16),
      }
    : null;
  const outsideTop = (frame ? frame.y + frame.h : bottom) + rowGap;
  const neighbours = sections.filter((section) => section.cards.length);
  if (neighbours.length) {
    if (columns > 1 && frame && neighbours.length > 1) {
      const lists: GridItem[][] = Array.from({ length: columns }, () => []);
      for (const { id, cards } of neighbours) {
        const list = lists.reduce((best, items) => (items.length < best.length ? items : best));
        list.push(heading(id), ...cards);
      }
      const neighbourRows = Array.from(
        { length: Math.max(...lists.map((list) => list.length)) },
        (_, i) => lists.map((list) => list[i])
      );
      bottom = placeRows(neighbourRows, outsideTop);
    } else {
      bottom = placeRows(
        neighbours.flatMap(({ id, cards }) => [[heading(id)], ...gridRows(cards)]),
        outsideTop
      );
    }
  }
  return {
    width: dimensions.width,
    height: Math.max(height, bottom + margin, frame ? frame.y + frame.h + margin : 0),
    cards,
    frame,
    sections: headings,
    room,
  };
}

export function routeSelectionView(
  picture: SelectionViewLayout,
  source: string,
  links: readonly SelectionLink[]
) {
  const routes = new Map<string, Point[]>(),
    labelBoxes = new Map<string, Rect>();
  const sourceCard = picture.cards.get(source);
  const sourceFrame = source === picture.room ? picture.frame : null;
  if (!sourceCard && !sourceFrame) return { routes, labelBoxes };
  const bottom = picture.frame ? picture.frame.y + picture.frame.h : 0;
  const items = links
    .flatMap((link) => {
      const id = link.from === source ? link.to : link.to === source ? link.from : null;
      if (!id || id === source) return [];
      const card = picture.cards.get(id) ?? picture.sections.get(id);
      if (card) return [{ link, x: card.x + card.w / 2, y: card.y, sign: -1 }];
      if (id !== picture.room || !picture.frame || !sourceCard) return [];
      const sign = sourceCard.y < bottom ? -1 : 1;
      return [{ link, x: picture.frame.x + gutter + 12, y: bottom, sign }];
    })
    .slice(0, maxLinks);
  items.sort((a, b) => a.y - b.y || a.x - b.x);
  const tier = new Map<number, number>();
  const sidePorts = [0, 0];
  const sideCapacity = sourceCard ? Math.floor((sourceCard.h - 6) / clearance) + 1 : maxLinks;
  const sourceCenter = sourceCard ? sourceCard.x + sourceCard.w / 2 : 0;
  for (const { link, x, y, sign } of items) {
    const rowTier = tier.get(y) ?? 0;
    tier.set(y, rowTier + 1);
    const approachY = y + sign * (labelLead + rowTier * clearance);
    let side = x < sourceCenter ? 0 : 1;
    const capacity = Math.min(6, sideCapacity);
    if (sidePorts[side] >= 6 || (sidePorts[side] >= capacity && sidePorts[1 - side] < capacity))
      side = 1 - side;
    const index = sidePorts[side]++;
    const direction = side === 0 ? -1 : 1;
    const edgeX = sourceCard ? sourceCard.x + (side === 0 ? 0 : sourceCard.w) : 0;
    const edgeY = sourceCard ? sourceCard.y + 3 + index * clearance : bottom;
    const trackX = sourceCard
      ? edgeX + direction * (index + 1) * clearance
      : margin + (index + 1) * clearance;
    let points: Point[] = [
      { x: edgeX, y: edgeY },
      { x: trackX, y: edgeY },
      { x: trackX, y: approachY },
      { x, y: approachY },
      { x, y },
    ];
    if (!sourceCard) points.shift();
    else if (index >= sideCapacity) {
      const extra = index - sideCapacity;
      const portX = edgeX - direction * (extra + 1) * clearance;
      const portY = sourceCard.y + sourceCard.h;
      points = [
        { x: portX, y: portY },
        { x: portX, y: portY + clearance * (extra + 1) },
        { x: trackX, y: portY + clearance * (extra + 1) },
        ...points.slice(2),
      ];
    }
    const path = points.filter(
      (point, i) => i === 0 || point.x !== points[i - 1].x || point.y !== points[i - 1].y
    );
    routes.set(link.key, link.from === source ? path : path.reverse());
    labelBoxes.set(link.key, {
      x: x - link.labelWidth / 2,
      y: sign < 0 ? y - link.labelHeight - 3 : y + 3,
      w: link.labelWidth,
      h: link.labelHeight,
    });
  }
  return { routes, labelBoxes };
}
