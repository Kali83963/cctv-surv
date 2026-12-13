// Heatmap binning (REQ-018-3, REQ-018-10): the classic UI's live average, history scale and
// time step, and the rasterising of cells into an RGBA image for the map.
import { hexRGB, rampColor } from './palette';

export const LIVE_ALPHA = 1 / 30; // 30-second exponential average
export const LIVE_MAX = 1; // live scale: 0..1 person per cell
export const LIVE_DROP = 0.003;

export const STEPS = [1, 5, 10, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200, 21600, 86400];

/** About 150 buckets over the range, snapped to a round step in seconds. */
export function pickStep(ms: number): number {
  const raw = ms / 1000 / 150;
  return STEPS.find((s) => s >= raw) ?? 86400;
}

export const key = (ix: number, iy: number) => `${ix},${iy}`;

/** One live frame folded into the running average; tiny cells are dropped. */
export function liveUpdate(prev: Map<string, number>, cells: [number, number, number][]): Map<string, number> {
  const next = new Map<string, number>();
  for (const [k, v] of prev) next.set(k, v * (1 - LIVE_ALPHA));
  for (const [ix, iy, c] of cells) {
    const k = key(ix, iy);
    next.set(k, (next.get(k) ?? 0) + LIVE_ALPHA * c);
  }
  for (const [k, v] of next) if (v < LIVE_DROP) next.delete(k);
  return next;
}

/** History scale: the 98th percentile, so one hot cell does not wash out the rest. */
export function scaleMax(values: number[]): number {
  if (!values.length) return 1;
  const v = [...values].sort((a, b) => a - b);
  return Math.max(v[Math.floor((v.length - 1) * 0.98)], 1e-6);
}

export interface Raster { width: number; height: number; data: Uint8ClampedArray }

/**
 * Cells (ix, iy from the grid origin, y up) as an RGBA image whose row 0 is the top (highest
 * iy). colorOf returns a hex colour or null for transparent.
 */
export function rasterize<T>(nx: number, ny: number, cells: Iterable<[number, number, T]>, colorOf: (v: T) => string | null): Raster {
  const data = new Uint8ClampedArray(nx * ny * 4);
  for (const [ix, iy, v] of cells) {
    if (ix < 0 || iy < 0 || ix >= nx || iy >= ny) continue;
    const c = colorOf(v);
    if (!c) continue;
    const [r, g, b] = hexRGB(c);
    const o = ((ny - 1 - iy) * nx + ix) * 4;
    data[o] = r; data[o + 1] = g; data[o + 2] = b; data[o + 3] = 255;
  }
  return { width: nx, height: ny, data };
}

/** Heat cells keyed "ix,iy" with values scaled by max; cells under 2 % are not drawn. */
export function heatRaster(nx: number, ny: number, heat: Map<string, number>, max: number): Raster {
  const cells: [number, number, number][] = [];
  for (const [k, v] of heat) {
    const [ix, iy] = k.split(',').map(Number);
    cells.push([ix, iy, v / max]);
  }
  return rasterize(nx, ny, cells, (t) => (t < 0.02 ? null : rampColor(t)));
}

/** The cell under a floor point. */
export function cellAt(originX: number, originY: number, cell: number, x: number, y: number): [number, number] {
  return [Math.floor((x - originX) / cell), Math.floor((y - originY) / cell)];
}

export function mean(xs: number[]): number | null {
  return xs.length ? xs.reduce((a, b) => a + b, 0) / xs.length : null;
}
