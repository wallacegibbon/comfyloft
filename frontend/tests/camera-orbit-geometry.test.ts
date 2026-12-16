import { describe, expect, it } from "vitest";

/**
 * Which side of the orbit ring an azimuth puts the handle on.
 *
 * The dial reads the way it is dragged and the number means the side of the picture: a positive azimuth puts the
 * handle on the right of the picture, and dragging right walks it there counting up. The reflection is not in the
 * preview — the graph's binding mirrors the bearing on the way out (`mirror360`), because the camera node counts
 * its angles from the subject. This test holds the preview's half of that bargain; `TestShippedAngleWorkflowMirrorsTheBearing`
 * holds the graph's.
 */
const { orbitOffset } = await import("@/components/canvas/camera-orbit-geometry");

describe("the ring's horizontal placement", () => {
    it("puts a positive azimuth on the right of the picture", () => {
        expect(orbitOffset(45, 1.8).x).toBeGreaterThan(0);
        expect(orbitOffset(316, 1.8).x).toBeLessThan(0);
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
            expect(Math.sign(x)).toBe(Math.sign(Math.sin((azimuth * Math.PI) / 180)));
        }
    });
});
