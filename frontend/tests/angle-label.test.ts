import { describe, expect, it } from "vitest";

/**
 * What an angle card says about itself, and what the graph it submits asks for.
 *
 * A multi-angle run carries two descriptions of the same three knobs: the card's own words (which become the
 * node's prompt, `string_a`) and the `<sks>` line the workflow's camera node emits (`string_b`). They are sent
 * together, so a card that names a different level than the node asks for puts two instructions in one request.
 * These tests hold the one place that was wrong, and the claim that the other two axes only ever differ in
 * granularity: the sides agree at every angle, and the shot size lands on the same word for the distances the
 * dialog offers.
 *
 * The words are the English dictionary's, because that is the fallback locale a test boots in — the check is
 * about which level is named, not about the Chinese wording of it.
 */
const { buildAngleLabel } = await import("@/lib/canvas/canvas-generation-helpers");

const label = (horizontalAngle: number, pitchAngle: number, cameraDistance = 4.8) => buildAngleLabel({ horizontalAngle, pitchAngle, cameraDistance, wideAngle: false });

/**
 * The camera node's own elevation buckets (`QwenMultiangleCameraNode.execute` in ComfyUI-qwenmultiangle):
 * below −15 a low-angle shot, −15 to 15 eye-level, 15 to 45 elevated, 45 and up high-angle. A card has three
 * words, so the two looking-down levels are one of them; what it must not do is call an eye-level shot a
 * top-down view.
 */
describe("the elevation a card names is the one the graph asks for", () => {
    it("calls the angles the node calls eye-level eye-level", () => {
        for (const pitch of [-14, -1, 0, 1, 9, 14]) {
            expect(label(0, pitch)).toContain("eye-level view");
            expect(label(0, pitch)).not.toContain("top-down");
            expect(label(0, pitch)).not.toContain("low-angle");
        }
    });

    it("calls 9 degrees eye-level, which is the run it used to describe as top-down", () => {
        // The dialog opens at 9, so every card it made without touching the knob said "9-degree top-down view"
        // beside the `eye-level shot` the same request asked for.
        expect(label(0, 9)).toContain("eye-level view");
    });

    it("names the level and keeps the number that was set", () => {
        expect(label(0, 54)).toContain("54-degree top-down view");
        expect(label(0, -26)).toContain("26-degree low-angle view");
    });

    // The node's boundaries are `< -15` and `>= 15`, so −15 is eye-level and 15 is looking down.
    it("follows the node's boundaries exactly", () => {
        expect(label(0, 15)).toContain("15-degree top-down view");
        expect(label(0, -15)).toContain("eye-level view");
        expect(label(0, -16)).toContain("16-degree low-angle view");
    });
});

/**
 * The sides. The card's buckets are cut at 15/45/75/135 and the node's at 22.5/67.5/112.5/157.5, so the two
 * tables name different buckets for the same camera position — and do, at angles between the edges. What neither
 * may do is name the *opposite* side, because that is the part of a camera angle a person can check by eye, and
 * it is the part that would make a card read as a lie. Front and back name no side at all, so they constrain
 * nothing.
 */
describe("the card never names the opposite side", () => {
    /** The node's table as a side: `right`, `left`, or none where it says front or back. */
    const nodeSide = (angle: number) => {
        const h = ((angle % 360) + 360) % 360;
        if (h < 22.5 || h >= 337.5) return null;
        if (h < 157.5) return "right";
        if (h < 202.5) return null;
        return "left";
    };

    /** The card's word for the same angle, as a side, read off the English sentence it draws. */
    const cardSide = (angle: number) => {
        const text = label(angle, 0);
        if (text.includes("front view")) return null;
        if (text.includes("right")) return "right";
        if (text.includes("left")) return "left";
        return null;
    };

    it("at every degree of the circle", () => {
        for (let angle = 0; angle < 360; angle += 1) {
            const node = nodeSide(angle);
            const card = cardSide(angle);
            if (node === null || card === null) continue;
            expect(card, `at ${angle} degrees`).toBe(node);
        }
    });

    // The six angles a real canvas held, read off `canvases/6b98fc0cfde7`. The sides agreed on all six; the
    // buckets differed at 63, 81 and 279, which is the granularity these tests do not claim to have removed.
    it("names a neighbouring bucket where the two tables are cut differently", () => {
        expect(label(63, -26)).toContain("right side view"); // the node asks `front-right quarter view`
        expect(label(81, 44)).toContain("back-right view"); // the node asks `right side view`
        expect(label(279, 9)).toContain("back-left view"); // the node asks `left side view`
        // And the sides those three still agree on:
        for (const angle of [63, 81, 279, 8, 46, 316]) {
            const node = nodeSide(angle);
            const card = cardSide(angle);
            if (node === null || card === null) continue;
            expect(card, `at ${angle} degrees`).toBe(node);
        }
    });
});

/**
 * The shot size, which is the third knob and the least wrong of the three: the card has a fourth word the node
 * has no counterpart for (中远景), and at the distances the dialog offers the two land on the same word anyway.
 */
describe("the shot size the card names", () => {
    it("is the medium shot at the distance a canvas used", () => {
        expect(label(46, 9, 4.8)).toContain("medium shot");
    });

    it("is close and wide at the ends the dialog offers", () => {
        expect(label(46, 9, 1)).toContain("close shot");
        expect(label(46, 9, 10)).toContain("wide shot");
    });
});
