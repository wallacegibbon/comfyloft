/**
 * Where an azimuth puts a point on the orbit ring, in the horizontal plane.
 *
 * **The sign is negative, and that is the one place this disagrees with the widget it came from**
 * (`ComfyUI-qwenmultiangle`'s `CameraWidget.ts`, whose Python twin is `_build_camera_info`): both spell the ring
 * as `+sin(azimuth)`, which puts the handle on one side of the subject for a positive azimuth while the picture
 * the workflow returns comes from the other. Measured on `canvases/6b98fc0cfde7`, two runs one degree apart in
 * mirror: 45° drew the handle at +X and returned a view of the subject's right flank, and 316° was the mirror of
 * both. A preview that points at the opposite side from the picture asks the person to aim at a place the run
 * will not go to — so this points where the picture comes from.
 *
 * Nothing else about the ring changes: the front (0°) and the back (180°) are untouched, the radius is the
 * caller's, and the elevation is applied by the caller.
 */
export function orbitOffset(azimuth: number, radius: number): { x: number; z: number } {
    const rad = (azimuth * Math.PI) / 180;
    return { x: -radius * Math.sin(rad), z: radius * Math.cos(rad) };
}
