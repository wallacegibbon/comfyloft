import type { CanvasNodeData } from "@/types/canvas";

/**
 * Where a new card goes when the canvas is not empty.
 *
 * **Why this exists.** Every tool that makes a card — a crop, a split, a captured frame, a joined clip, a
 * generated child — has to put it somewhere, and "beside the card it came from" is the wrong answer as soon as
 * that spot is taken: the new card lands on top of an old one, and the first thing the user does is untangle
 * two things they never asked to stack. The frame capture asked what was there and stepped down until it
 * cleared; the tools that make four cards at once did not ask at all, which is the overlap that got reported
 * and fixed (#370). One place answers the question, so every tool asks.
 *
 * **What it does not decide.** Which spot to try. That is the part that knows what the new card is for — a
 * derived card belongs beside its source, a duplicate beside the original — so each caller names its own
 * anchor, and this only says whether that spot is free and where the first free one below it is.
 */

/** How far clear of the card a derived card is drawn. */
const DERIVED_GAP = 96;

/** How far below a blocked spot the next attempt starts: the card's own height, plus room to see the gap. */
const CLEAR_STEP = 24;

/** A card's box, as far as placement cares: which card it is, where it is, and how big it is. Every card on
 * the canvas is one, so callers pass their nodes and never name this. */
type PlacementCard = Pick<CanvasNodeData, "id" | "position" | "width" | "height">;

/** Would a card of this size, placed at this corner, lie on top of `card`? */
function liesOn(at: { x: number; y: number }, size: { width: number; height: number }, card: PlacementCard) {
    return card.position.x < at.x + size.width && card.position.x + card.width > at.x && card.position.y < at.y + size.height && card.position.y + card.height > at.y;
}

/**
 * The first corner at or below `at` where a card of `size` lies on nothing in `occupied`.
 *
 * `at` itself is returned whenever it is free, which is the usual case: the scan is what makes the exception
 * legible, not a rule that cards never sit beside one another. `occupied` is everything already on the canvas
 * *plus* the cards the same call is placing — a grid of four has to clear its own second row, not only the
 * cards drawn before it. The search always ends: each step is the card's own height plus a gap, so it leaves
 * any finite set of cards behind.
 */
function placeClearOf(size: { width: number; height: number }, at: { x: number; y: number }, occupied: PlacementCard[]): { x: number; y: number } {
    let y = at.y;
    while (occupied.some((card) => liesOn({ x: at.x, y }, size, card))) {
        y += size.height + CLEAR_STEP;
    }
    return { x: at.x, y };
}

/**
 * Where a card made *from* another one goes: beside it, clear of everything else.
 *
 * The source is never an obstacle — a child pushed a screen away from the thing it was cut out of is worse than
 * the overlap it was avoiding — so it is filtered out here rather than left to each caller to remember.
 */
export function placeBeside(source: PlacementCard, size: { width: number; height: number }, occupied: PlacementCard[]): { x: number; y: number } {
    return placeBesideAt(source, size, { x: source.position.x + source.width + DERIVED_GAP, y: source.position.y }, occupied);
}

/** The same, for a card whose row is centred on the card it came from — a frame taken out of a film. */
export function placeBesideCentred(source: PlacementCard, size: { width: number; height: number }, occupied: PlacementCard[]): { x: number; y: number } {
    return placeBesideAt(source, size, { x: source.position.x + source.width + DERIVED_GAP, y: source.position.y + source.height / 2 - size.height / 2 }, occupied);
}

/** Where the second card of a pair goes: below the card both were made from, clear of everything else. */
export function placeBelow(source: PlacementCard, size: { width: number; height: number }, occupied: PlacementCard[]): { x: number; y: number } {
    return placeBesideAt(source, size, { x: source.position.x, y: source.position.y + source.height + DERIVED_GAP }, occupied);
}

/** One anchor, one obstacle list with the source taken out of it — the three placements above differ only in where they aim. */
function placeBesideAt(source: PlacementCard, size: { width: number; height: number }, at: { x: number; y: number }, occupied: PlacementCard[]) {
    return placeClearOf(
        size,
        at,
        occupied.filter((card) => card.id !== source.id),
    );
}
