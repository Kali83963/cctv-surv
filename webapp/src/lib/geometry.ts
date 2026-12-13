// Geometry for the editors (REQ-018-6, REQ-018-10): hit tests, snapping, door cuts and the
// polygon checks the classic floor editor did (SPEC-016 REQ-016-10).
import type { GeoAny, Wall } from '../api/types';

export type XY = [number, number];

export const round3 = (v: number) => Math.round(v * 1000) / 1000;

export function distSeg(px: number, py: number, ax: number, ay: number, bx: number, by: number): { d: number; t: number } {
  const dx = bx - ax, dy = by - ay, L = dx * dx + dy * dy;
  const t = L ? Math.max(0, Math.min(1, ((px - ax) * dx + (py - ay) * dy) / L)) : 0;
  return { d: Math.hypot(px - (ax + t * dx), py - (ay + t * dy)), t };
}

export function inRing(ring: number[][], x: number, y: number): boolean {
  let inside = false;
  for (let i = 0, j = ring.length - 1; i < ring.length; j = i++) {
    const [xi, yi] = ring[i], [xj, yj] = ring[j];
    if ((yi > y) !== (yj > y) && x < ((xj - xi) * (y - yi)) / (yj - yi) + xi) inside = !inside;
  }
  return inside;
}

export function ringArea(ring: number[][]): number {
  let a = 0;
  for (let i = 0, j = ring.length - 1; i < ring.length; j = i++) a += ring[j][0] * ring[i][1] - ring[i][0] * ring[j][1];
  return Math.abs(a) / 2;
}

/** Vertex mean of a ring; a closed ring's repeated last vertex is not counted twice. */
export function ringCentroid(ring: number[][]): XY {
  const closed = ring.length > 1 && ring[0][0] === ring[ring.length - 1][0] && ring[0][1] === ring[ring.length - 1][1];
  const n = closed ? ring.length - 1 : ring.length;
  let x = 0, y = 0;
  for (let i = 0; i < n; i++) { x += ring[i][0]; y += ring[i][1]; }
  return [x / (n || 1), y / (n || 1)];
}

/** Polygons of a GeoJSON geometry, as arrays of rings. */
export function geomPolys(g: GeoAny | null | undefined): number[][][][] {
  if (!g) return [];
  if (g.type === 'Polygon') return [g.coordinates];
  if (g.type === 'MultiPolygon') return g.coordinates;
  if (g.type === 'GeometryCollection') return g.geometries.flatMap(geomPolys);
  return [];
}

/** Lines of a GeoJSON geometry (walls are a MultiLineString). */
export function geomLines(g: GeoAny | null | undefined): number[][][] {
  if (!g) return [];
  if (g.type === 'MultiLineString') return g.coordinates;
  if (g.type === 'LineString') return [g.coordinates];
  if (g.type === 'GeometryCollection') return g.geometries.flatMap(geomLines);
  return [];
}

/** Whether a point is inside a polygon set: inside an outer ring and outside its holes. */
export function inPolys(polys: number[][][][], x: number, y: number): boolean {
  return polys.some((p) => p[0] && inRing(p[0], x, y) && !p.slice(1).some((h) => inRing(h, x, y)));
}

export interface SnapTarget { x: number; y: number; key: string }

/** Wall endpoints and zone vertices, keyed so a dragged one can skip itself. */
export function snapTargets(walls: Wall[], zones: { polygon: XY[] }[]): SnapTarget[] {
  const out: SnapTarget[] = [];
  walls.forEach((w, i) => { out.push({ x: w[0], y: w[1], key: `w${i}:0` }, { x: w[2], y: w[3], key: `w${i}:1` }); });
  zones.forEach((z, i) => z.polygon.forEach((p, k) => out.push({ x: p[0], y: p[1], key: `z${i}:${k}` })));
  return out;
}

/**
 * snap returns the floor point for a cursor: the nearest target within tolPx screen pixels,
 * else the cursor point rounded to mm, held at 0°/90° from anchor when ortho is set.
 * toScreen maps floor metres to pixels.
 */
export function snap(
  cursor: XY, cursorPx: XY, targets: SnapTarget[], toScreen: (x: number, y: number) => XY,
  tolPx: number, anchor: XY | null, ortho: boolean, skip?: string,
): { p: XY; snapped: boolean } {
  let best: XY | null = null, bd = tolPx;
  for (const t of targets) {
    if (t.key === skip) continue;
    const [sx, sy] = toScreen(t.x, t.y);
    const d = Math.hypot(sx - cursorPx[0], sy - cursorPx[1]);
    if (d < bd) { bd = d; best = [t.x, t.y]; }
  }
  if (best) return { p: best, snapped: true };
  let [x, y] = cursor;
  if (ortho && anchor) {
    if (Math.abs(x - anchor[0]) > Math.abs(y - anchor[1])) y = anchor[1]; else x = anchor[0];
  }
  return { p: [round3(x), round3(y)], snapped: false };
}

/**
 * cutDoor splits a wall at fraction t with a gap of width metres centred there. It returns the
 * remaining pieces (0, 1 or 2), or an error when the door is as wide as the wall.
 */
export function cutDoor(w: Wall, t: number, width: number): { pieces: Wall[] } | { error: string } {
  if (!(width > 0)) return { error: 'Enter a door width.' };
  const L = Math.hypot(w[2] - w[0], w[3] - w[1]);
  const c = t * L, a = c - width / 2, b = c + width / 2;
  if (a <= 0.01 && b >= L - 0.01) {
    return { error: `The door (${width.toFixed(2)} m) is as wide as the wall (${L.toFixed(2)} m): delete the wall instead.` };
  }
  const at = (d: number): XY => [round3(w[0] + ((w[2] - w[0]) * d) / L), round3(w[1] + ((w[3] - w[1]) * d) / L)];
  const pieces: Wall[] = [];
  if (a > 0.01) pieces.push([w[0], w[1], ...at(a)]);
  if (b < L - 0.01) pieces.push([...at(b), w[2], w[3]]);
  return { pieces };
}

function segsCross(a: XY, b: XY, c: XY, d: XY): boolean {
  const o = (p: XY, q: XY, r: XY) => Math.sign((q[0] - p[0]) * (r[1] - p[1]) - (q[1] - p[1]) * (r[0] - p[0]));
  const o1 = o(a, b, c), o2 = o(a, b, d), o3 = o(c, d, a), o4 = o(c, d, b);
  return o1 * o2 < 0 && o3 * o4 < 0;
}

/**
 * Local checks of a zone polygon before saving; the server checks again (REQ-016-6). Returns
 * the first problem found: too few corners, edges that cross each other, or zero area.
 */
export function polygonProblems(poly: XY[]): string[] {
  if (poly.length < 3) return ['A zone needs at least 3 corners.'];
  // Crossing first: a symmetric bow-tie also has zero signed area.
  const n = poly.length;
  for (let i = 0; i < n && n >= 4; i++) {
    for (let j = i + 1; j < n; j++) {
      if (j === i + 1 || (i === 0 && j === n - 1)) continue; // neighbours share a corner
      if (segsCross(poly[i], poly[(i + 1) % n], poly[j], poly[(j + 1) % n])) {
        return [`Edges ${i + 1} and ${j + 1} cross: the outline must not intersect itself.`];
      }
    }
  }
  return ringArea(poly) < 1e-6 ? ['The zone has no area.'] : [];
}

/** The next free id of the form prefix-n. */
export function nextId(prefix: string, taken: Iterable<string>): { id: string; n: number } {
  const ids = new Set(taken);
  let n = ids.size + 1;
  while (ids.has(`${prefix}-${n}`)) n++;
  return { id: `${prefix}-${n}`, n };
}

/** Leave-one-out worst georeference point: removing it improves the fit most. */
export function worstPoint(fit: { rms_error_m: number; without_rms_m: number[] | null; idx: number[] } | null): number {
  if (!fit || !fit.without_rms_m || fit.rms_error_m < 0.05) return -1;
  let best = 0;
  fit.without_rms_m.forEach((v, i) => { if (v < fit.without_rms_m![best]) best = i; });
  return fit.idx[best];
}
