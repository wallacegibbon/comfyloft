import { describe, expect, it } from "vitest";

/**
 * Which side of the orbit ring an azimuth puts the handle on.
 *
 * This sign is the one place the preview disagrees with the widget it was copied from, and it was wrong for as
 * long as it was copied: the ring was drawn at `+sin(azimuth)`, so the handle sat on the side opposite the
 * picture the workflow returns (measured — `canvases/6b98fc0cfde7` held 45° and 316°, one degree apart in
 * mirror, and each disagreed with where its own handle was drawn). The test holds the side, so the next person
 * to "sync with upstream" has to break it on purpose.
 */
const { orbitOffset } = await import("@/components/canvas/camera-orbit-geometry");

describe("the ring's horizontal placement", () => {
    it("puts a positive azimuth on the side the picture comes from", () => {
        // 45° returned a view of the subject's right flank, which is the −X side of the card.
        expect(orbitOffset(45, 1.8).x).toBeLessThan(0);
        // 316° returned the mirror of it.
        expect(orbitOffset(316, 1.8).x).toBeGreaterThan(0);
    });

    it("leaves the front and the back alone", () => {
        expect(orbitOffset(0, 1.8).x).toBeCloseTo(0, 10);
        expect(orbitOffset(0, 1.8).z).toBeCloseTo(1.8, 10);
        expect(orbitOffset(180, 1.8).x).toBeCloseTo(0, 10);
        expect(orbitOffset(180, 1.8).z).toBeCloseTo(-1.8, 10);
    });

    it("sweeps the whole circle at the caller's radius", () => {
        for (let azimuth = 0; azimuth < 360; azimuth += 15) {
            const { x, z } = orbitOffset(azimuth, 2.5);
            expect(Math.hypot(x, z)).toBeCloseTo(2.5, 10);
            // The handle is never on the wrong side of the axis the azimuth names.
            expect(Math.sign(x)).toBe(Math.sign(-Math.sin((azimuth * Math.PI) / 180)));
        }
    });
});
