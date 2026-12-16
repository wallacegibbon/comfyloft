/**
 * Where an azimuth puts a point on the orbit ring, in the horizontal plane.
 *
 * **The dial reads the way it is dragged, and the number means the side of the picture.** A positive azimuth puts
 * the handle on the +X side of the card — the right of the picture a person is looking at — and dragging right
 * moves it there, counting up. The reflection this used to carry is not here any more: the camera node counts its
 * bearings from the *subject*, which is the mirror of the side a viewer sees, so the mirror lives in the graph's
 * binding (`mirror360`, `workflows/registry.json`) and not in the preview. Measured on `canvases/6b98fc0cfde7`:
 * 45° and 316°, one degree apart in mirror, each returned the view from the side opposite where this ring used to
 * draw its handle (#378, amended by #379).
 *
 * The radius is the caller's and the elevation is applied by the caller.
 */
export function orbitOffset(azimuth: number, radius: number): { x: number; z: number } {
    const rad = (azimuth * Math.PI) / 180;
    return { x: radius * Math.sin(rad), z: radius * Math.cos(rad) };
}
