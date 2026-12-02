import { describe, expect, it } from "vitest";

import { placeBelow, placeBeside, placeBesideCentred } from "@/lib/canvas/canvas-node-placement";

/**
 * The arithmetic the canvas relies on when it puts a card somewhere: a free spot is taken as asked, a taken
 * one is stepped past — one step is the card's own height plus the 24 gap — and the card a new one was made
 * from is never in the way. The numbers are written out rather than derived in the assertion, so changing the
 * step or the gap fails here instead of quietly moving cards around on someone's canvas.
 */

/** A card on the canvas, only as far as placement cares about it — the same shape a node has. */
function card(id: string, x: number, y: number, width = 400, height = 300) {
    return { id, position: { x, y }, width, height };
}

const SIZE = { width: 200, height: 150 };
const STEP = SIZE.height + 24;

describe("placeBeside", () => {
    it("takes the spot beside the source when nothing is there", () => {
        const source = card("source", 0, 0, 640, 640);
        expect(placeBeside(source, SIZE, [source, card("somewhere else", 0, 900)])).toEqual({ x: 736, y: 0 });
    });

    it("is never pushed away by the card it was made from", () => {
        // A source that fills the row would otherwise chase its own child down the canvas.
        const wide = card("source", 0, 0, 2000, 2000);
        expect(placeBeside(wide, SIZE, [wide])).toEqual({ x: 2096, y: 0 });
    });

    it("steps down past a card it would have covered, and stops when it is clear", () => {
        const source = card("source", 0, 0, 640, 640);
        const neighbour = card("neighbour", 700, 0, 400, 400);
        // The neighbour runs to y 400, so three steps of 174 are needed to get below it.
        expect(placeBeside(source, SIZE, [source, neighbour])).toEqual({ x: 736, y: 3 * STEP });
    });

    it("walks over a stack of cards, one step per card", () => {
        const source = card("source", 0, 0, 640, 640);
        const stack = [card("a", 700, 0, 400, 300), card("b", 700, 300, 400, 300), card("c", 700, 600, 400, 300)];
        // The three run from y 0 to y 900, and a card placed at 0 is stepped 174 at a time until it is clear
        // of the last one.
        expect(placeBeside(source, SIZE, [source, ...stack])).toEqual({ x: 736, y: 6 * STEP });
    });

    it("clears the cards the same call is placing, not only the ones drawn before it", () => {
        // A split places a grid; the second row of that grid would land on the first if the scan only looked
        // at the nodes that were already on the canvas.
        const source = card("source", 0, 0, 640, 640);
        const firstRow = card("piece-0", 736, 0, SIZE.width, SIZE.height);
        expect(placeBeside(source, SIZE, [source, firstRow])).toEqual({ x: 736, y: STEP });
    });
});

describe("placeBesideCentred", () => {
    it("centres the new card on the row of the card it came from", () => {
        const film = card("film", 0, 100, 640, 360);
        expect(placeBesideCentred(film, SIZE, [film])).toEqual({ x: 736, y: 205 });
    });

    it("still clears the canvas when the centred row is taken", () => {
        const film = card("film", 0, 100, 640, 360);
        const neighbour = card("neighbour", 700, 150, 400, 200);
        expect(placeBesideCentred(film, SIZE, [film, neighbour]).y).toBe(205 + STEP);
    });
});

describe("placeBelow", () => {
    it("puts the second half of a pair under the card both were made from", () => {
        const source = card("source", 0, 0, 640, 640);
        expect(placeBelow(source, SIZE, [source])).toEqual({ x: 0, y: 736 });
    });

    it("moves down when the spot under the source is taken", () => {
        const source = card("source", 0, 0, 640, 640);
        const below = card("other", 0, 700, 400, 300);
        // The card underneath runs to y 1000, so the first step to 910 is still on it.
        expect(placeBelow(source, SIZE, [source, below])).toEqual({ x: 0, y: 736 + 2 * STEP });
    });
});
