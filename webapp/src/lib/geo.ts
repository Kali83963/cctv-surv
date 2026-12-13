// Floor metres ↔ WGS84 (SPEC-018 D3). A floor is drawn in its site's WGS84 frame through its
// placement: the WGS84 position of the floor's (0, 0), and the bearing of its +x axis. Floors
// without a placement (until SPEC-019 places them) use a nominal one at 0°, 0°, so the map
// still works offline with no base map. Over a campus (< 5 km) an equirectangular projection
// about the origin is exact to millimetres, far below the analytics cell size.

export interface Placement {
  lon: number;
  lat: number;
  /** Counter-clockwise rotation of the floor's +x axis from east, in degrees. */
  rotation_deg: number;
}

export const NOMINAL: Placement = { lon: 0, lat: 0, rotation_deg: 0 };

/** Metres per degree of latitude on the WGS84 sphere used by Web Mercator. */
export const M_PER_DEG = (Math.PI * 6378137) / 180;

export function toLngLat(pl: Placement, x: number, y: number): [number, number] {
  const a = (pl.rotation_deg * Math.PI) / 180;
  const e = x * Math.cos(a) - y * Math.sin(a);
  const n = x * Math.sin(a) + y * Math.cos(a);
  const lat = pl.lat + n / M_PER_DEG;
  const lon = pl.lon + e / (M_PER_DEG * Math.cos((pl.lat * Math.PI) / 180));
  return [lon, lat];
}

export function fromLngLat(pl: Placement, lon: number, lat: number): [number, number] {
  const e = (lon - pl.lon) * M_PER_DEG * Math.cos((pl.lat * Math.PI) / 180);
  const n = (lat - pl.lat) * M_PER_DEG;
  const a = (pl.rotation_deg * Math.PI) / 180;
  return [e * Math.cos(a) + n * Math.sin(a), -e * Math.sin(a) + n * Math.cos(a)];
}

/** The four corners of an axis-aligned floor rectangle, as BitmapLayer bounds
 * (bottom-left, top-left, top-right, bottom-right). */
export function rectBounds(pl: Placement, x0: number, y0: number, w: number, h: number): [number, number][] {
  return [toLngLat(pl, x0, y0), toLngLat(pl, x0, y0 + h), toLngLat(pl, x0 + w, y0 + h), toLngLat(pl, x0 + w, y0)];
}

/** [[west, south], [east, north]] of a floor rectangle, for fitBounds. */
export function lngLatBox(pl: Placement, x0: number, y0: number, w: number, h: number): [[number, number], [number, number]] {
  const c = rectBounds(pl, x0, y0, w, h);
  const lons = c.map((p) => p[0]);
  const lats = c.map((p) => p[1]);
  return [[Math.min(...lons), Math.min(...lats)], [Math.max(...lons), Math.max(...lats)]];
}

/** Plan image corners through the affine plan transform t (px → floor m), as BitmapLayer bounds. */
export function planBounds(pl: Placement, t: number[], w: number, h: number): [number, number][] {
  const m = (u: number, v: number): [number, number] => toLngLat(pl, t[0] * u + t[1] * v + t[2], t[3] * u + t[4] * v + t[5]);
  // Image row 0 is the top of the picture: bottom-left is (0, h).
  return [m(0, h), m(0, 0), m(w, 0), m(w, h)];
}
