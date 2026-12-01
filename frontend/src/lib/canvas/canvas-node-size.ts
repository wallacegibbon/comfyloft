import { getNodeSpec } from "@/constant/canvas";
import { IMAGE_MAX_RATIO } from "@/lib/media-size";
import { planRunShape, runAskOf, type MediaShape, type RunAsk } from "@/lib/canvas/run-shape";
import { CanvasNodeType, type CanvasNodeData } from "@/types/canvas";
import type { AiConfig } from "@/stores/use-config-store";

/**
 * The card's box.
 *
 * A card frames a picture, so its box is that picture's shape. While the picture does not exist yet that shape is
 * the one the next run is asked to draw; once it exists, it is the picture's own pixels (#364). Nothing here
 * decides what either of those is — `run-shape.ts` answers the ask from the graph the run will submit, and the
 * file the run wrote answers the rest — and nothing here is allowed to make a card a different shape than the
 * picture it holds.
 */

/**
 * The smallest a card may be: one number for the user's drag, for anything else that resizes a card, and for the
 * agent's `resize_node`.
 *
 * The drag clamped to these and nothing else did, so an agent asking for a 100-pixel card had no floor to be told
 * about, and a card drawn below one could not be dragged back. They are the same two numbers, in the one place
 * every reader looks.
 */
export const NODE_MIN_SIZE = { width: 220, height: 160 };

/**
 * The shape of the picture a card holds: its own pixels when they are known, else the box the card has.
 *
 * `naturalWidth`/`naturalHeight` are written when a picture lands, so a card that has one answers from the picture
 * rather than from itself. A card with neither (an empty one) keeps the box it happens to have, which is why the
 * fallback is the box and not a constant.
 */
export function nodeShape(node: Pick<CanvasNodeData, "width" | "height" | "metadata">): MediaShape {
    return { width: node.metadata?.naturalWidth || node.width, height: node.metadata?.naturalHeight || node.height || 1 };
}

/** A card's shape as a ratio, for the readers that resize one side and must keep the other. */
export function nodeRatio(node: Pick<CanvasNodeData, "width" | "height" | "metadata">) {
    const shape = nodeShape(node);
    return shape.width / Math.max(1, shape.height);
}

/**
 * The box that holds a shape inside a box: the shape itself, inside the limits, never under the floor.
 *
 * Nothing in this file knows a card has a frame: a frame is drawn outside the box (#360), so a shape needs no
 * room made in it for one, and `canvas-card-frame.ts` is where the frame's own numbers live.
 *
 * This is the only code in the canvas that turns a shape into a size, and every writer of a card's box goes
 * through it — a run's ask, a pasted picture, a crop, a frame out of a film. The floor matters more than it looks:
 * a 9:16 card fitted into a 340×240 one is 135 wide, which no drag and no `resize_node` call would accept (#270).
 * Growing the pair keeps the shape and lands on the narrowest card the canvas will hold.
 *
 * The floor is what the drag and `resize_node` refuse to go under, so it is honoured: the pair grows. A shape
 * outside the aspect the canvas accepts for a picture is material rather than an ask, and no pair both keeps it
 * and stays inside a card — those are kept inside the limits, so a panorama stays a panorama instead of becoming
 * a card 3200 wide. Something that is not a card — a preview drawn inside one — passes no floor, because it has to
 * stay inside the card that holds it.
 *
 * The box this returns is the picture's rect, exactly: no room is made in it for a frame, because a card's frame
 * is drawn outside it (#360). A card drawn at a ratio and a picture painted inside it with `object-contain`
 * therefore have nothing left between them.
 */
export function fitBox(shape: MediaShape, limits: MediaShape, floor: MediaShape = NODE_MIN_SIZE): MediaShape {
    const ratio = shape.width / Math.max(1, shape.height);
    if (!Number.isFinite(ratio) || ratio <= 0) return { width: limits.width, height: limits.height };
    const box = ratio >= limits.width / Math.max(1, limits.height) ? { width: limits.width, height: limits.width / ratio } : { width: limits.height * ratio, height: limits.height };
    const grow = Math.max(floor.width / box.width, floor.height / box.height);
    if (grow <= 1 || ratio > IMAGE_MAX_RATIO || ratio < 1 / IMAGE_MAX_RATIO) return box;
    return { width: box.width * grow, height: box.height * grow };
}

/**
 * The boxes of a split's grid, every card its own picture's shape.
 *
 * A split's cut lines are the user's — the dialog drags them — so its pieces are not one shape, and no single
 * cell can frame them all: drawing every card at the first piece's shape bands a card around every piece the
 * cuts made narrower, which is #364's defect wearing a grid. So each column is as wide as the pictures in it
 * and each row as tall as the pictures in it, and one scale turns those pixel measurements into card boxes.
 *
 * One scale for the whole grid is what keeps the pieces tiling the way the picture they were cut out of did —
 * the composition survives the split, which is the only thing a grid of pieces is for. `limits` is the box the
 * grid is drawn inside, the card the pieces came from, and the scale is the one `fitBox` would use for that
 * card: the grid comes back about the size of the picture it was split.
 *
 * The floor holds per card, as it does everywhere (#270): the scale grows rather than a card being drawn under
 * what a drag and `resize_node` would refuse. A picture outside the aspect the canvas accepts for one is
 * material, not an ask, and is left at the scale the grid asks for — the same exception `fitBox` makes, since a
 * strip 100×3000 would otherwise scale the whole grid to a screenful.
 *
 * Answers with the box of each piece, in the order it was handed in, plus the width of every column and the
 * height of every row: the caller places a card by running those sums and adding its own gap.
 */
export function splitGridBoxes(pieces: Array<{ shape: MediaShape; row: number; column: number }>, limits: MediaShape): { boxes: MediaShape[]; columnWidths: number[]; rowHeights: number[] } {
    const columnCount = pieces.reduce((widest, piece) => Math.max(widest, piece.column + 1), 0);
    const rowCount = pieces.reduce((tallest, piece) => Math.max(tallest, piece.row + 1), 0);
    const columnWidths = Array.from({ length: columnCount }, (_, column) => Math.max(0, ...pieces.filter((piece) => piece.column === column).map((piece) => piece.shape.width)));
    const rowHeights = Array.from({ length: rowCount }, (_, row) => Math.max(0, ...pieces.filter((piece) => piece.row === row).map((piece) => piece.shape.height)));
    const grid = { width: columnWidths.reduce((total, width) => total + width, 0), height: rowHeights.reduce((total, height) => total + height, 0) };
    if (grid.width <= 0 || grid.height <= 0) return { boxes: pieces.map((piece) => ({ ...piece.shape })), columnWidths, rowHeights };

    let scale = Math.min(limits.width / grid.width, limits.height / grid.height);
    const floorFor = (shape: MediaShape) => {
        const ratio = shape.width / Math.max(1, shape.height);
        if (ratio > IMAGE_MAX_RATIO || ratio < 1 / IMAGE_MAX_RATIO) return 1;
        return Math.max(NODE_MIN_SIZE.width / (shape.width * scale), NODE_MIN_SIZE.height / (shape.height * scale));
    };
    const grow = Math.max(1, ...pieces.map((piece) => floorFor({ width: columnWidths[piece.column] || 1, height: rowHeights[piece.row] || 1 })));
    scale *= grow;
    return {
        boxes: pieces.map((piece) => ({ width: (columnWidths[piece.column] || 0) * scale, height: (rowHeights[piece.row] || 0) * scale })),
        columnWidths: columnWidths.map((width) => width * scale),
        rowHeights: rowHeights.map((height) => height * scale),
    };
}

/** The ceiling a picture card is drawn under. A film's own ceiling is smaller, and lives with the film's writer. */
export const IMAGE_CARD_MAX_SIZE = { width: 640, height: 640 };

/**
 * The box a card is drawn at for the run it is about to make.
 *
 * This is why an empty card is already the shape of the picture it will hold: the box is decided by the ask — the
 * node's own settings first, the canvas's otherwise, the same precedence `buildGenerationConfig` uses — and the
 * ask's shape is what the graph the run will submit says it is, not what this file would guess (#359). A card of
 * a kind with no shape (words, a sound, a group) keeps the box its type starts with.
 */
export function nodeSizeForRun(config: AiConfig, node: Pick<CanvasNodeData, "type" | "metadata">, ask?: RunAsk) {
    const spec = getNodeSpec(node.type);
    const shape = planRunShape(config, node.type, ask || runAskOf(node.metadata, config)).shape;
    return shape ? fitBox(shape, { width: spec.width, height: spec.height }) : { width: spec.width, height: spec.height };
}

/**
 * The box a card takes for the run it is about to start — and nothing when that run states no shape.
 *
 * This is the moment the ask is known, and the only moment it should be acted on: the card takes the shape before
 * the run so it frames the picture rather than banding it, and a run that keeps its word lands in that box
 * (#354). A card already drawn at that shape answers with `{}` and does not move; one written by an older build
 * settles once, at the press, instead of mid-run. A run that does not keep its word is settled afterwards, by
 * `settleCardToPicture`, from the pixels it actually drew (#364).
 *
 * `ask` is the record of the run about to happen (`buildImageGenerationMetadata`'s output), because a run may be
 * asked something the node's stored settings do not say — an inpaint asked for the source's shape, an upscale
 * asked for nothing at all. Both are read from the graph's answer, so a step card is drawn at the shape of the
 * picture it was handed rather than at its parent's box (#293).
 */
export function cardBoxForRun(config: AiConfig, node: Pick<CanvasNodeData, "type" | "width" | "height" | "metadata">, ask?: RunAsk, source?: MediaShape): Partial<MediaShape> {
    const shape = planRunShape(config, node.type, ask || runAskOf(node.metadata, config), source).shape;
    if (!shape) return {};
    const size = fitBox(shape, { width: node.width, height: node.height });
    return Math.abs(size.width - node.width) < 0.5 && Math.abs(size.height - node.height) < 0.5 ? {} : size;
}

/**
 * A card that holds a picture, at the rect of that picture.
 *
 * This is the identity in the ordinary case, and that is the whole design: the card was drawn at the shape the
 * run was told to draw, a graph that keeps its word draws that shape, and nothing moves. It exists for the other
 * case. A graph can answer with a shape other than the one its contract claimed — an edit graph follows the
 * picture it was handed while what was published about it named a square, a model rounds its canvas to its own
 * grid, an author's node ignores the size it was sent. The card was then framed for a picture that is not
 * coming, and the difference between the two boxes is drawn on the canvas as a band beside the picture.
 *
 * The pixels are the one statement about the shape that cannot be wrong, so the box is settled to them (#364).
 * This is why the band cannot be fixed by describing graphs more carefully: correctness about a graph is a claim,
 * and the picture is a fact.
 *
 * The ratio comes from the picture and the pair is fitted inside the box the card already has, so a picture never
 * makes a card bigger than the one it was given — except where the floor grows it, which is the same floor a drag
 * and `resize_node` refuse to go under, and a card settled under it could not be held. The corner stays where it
 * is, as every other writer of a box leaves it (#270).
 *
 * A film's card is left to its ask. A film's shape is never unstated (`videoPixelsForAsk` answers from the tier
 * alone), and the graphs that draw one take width and height from the request, so the ask and the answer cannot
 * come apart the way a picture's can.
 */
export function settleCardToPicture(node: CanvasNodeData): CanvasNodeData {
    if (node.type !== CanvasNodeType.Image) return node;
    const width = node.metadata?.naturalWidth;
    const height = node.metadata?.naturalHeight;
    if (!width || !height) return node;
    const box = fitBox({ width, height }, { width: node.width, height: node.height });
    if (Math.abs(box.width - node.width) < 0.5 && Math.abs(box.height - node.height) < 0.5) return node;
    return { ...node, width: box.width, height: box.height };
}
