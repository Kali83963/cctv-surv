// deck.gl layers of a floor (REQ-018-3): the classic map's layers in the site's WGS84 frame.
import { BitmapLayer, PathLayer, PolygonLayer, TextLayer, LineLayer } from '@deck.gl/layers';
import type { Layer } from '@deck.gl/core';
import type { Camera, Coverage, Floor, Quality } from '../api/types';
import { type Placement, planBounds, rectBounds, toLngLat } from '../lib/geo';
import { geomLines, geomPolys, ringCentroid } from '../lib/geometry';
import { heatRaster, rasterize, type Raster } from '../lib/heat';
import { QUALITY, camStatus, hexRGB, INK, WALL } from '../lib/palette';

type RGBA = [number, number, number, number];
const rgba = (hex: string, a = 255): RGBA => [...hexRGB(hex), a] as RGBA;

export interface FloorLayerOpts {
  pl: Placement;
  floor: Floor;
  coverage?: Coverage | null;
  quality?: Quality | null;
  plan?: HTMLImageElement | ImageBitmap | null;
  heat?: Map<string, number>;
  heatMax?: number;
  show: { plan: boolean; heat: boolean; quality: boolean; fov: boolean; blind: boolean; zones: boolean };
  /** Zone label second lines (count / capacity), by zone id. */
  zoneText?: Map<string, string>;
  highlightCamera?: string | null;
  /** A camera placement preview (Add camera), floor metres. */
  pin?: [number, number] | null;
}

function toCanvas(r: Raster): HTMLCanvasElement {
  const c = document.createElement('canvas');
  c.width = r.width;
  c.height = r.height;
  c.getContext('2d')!.putImageData(new ImageData(r.data as unknown as Uint8ClampedArray<ArrayBuffer>, r.width, r.height), 0, 0);
  return c;
}

const NEAREST = { minFilter: 'nearest', magFilter: 'nearest' } as const;

/** Blind spots as a hatched texture (texture, not colour, marks them: REQ-018-10). */
function blindCanvas(f: Floor, cov: Coverage): HTMLCanvasElement | null {
  const polys = geomPolys(cov.blind_spots);
  if (!polys.length) return null;
  const s = Math.min(12, 4096 / Math.max(f.width_m, f.height_m)); // px per metre
  const c = document.createElement('canvas');
  c.width = Math.max(1, Math.round(f.width_m * s));
  c.height = Math.max(1, Math.round(f.height_m * s));
  const ctx = c.getContext('2d')!;
  const p = document.createElement('canvas');
  p.width = p.height = 8;
  const g = p.getContext('2d')!;
  g.strokeStyle = 'rgba(80,80,80,.6)';
  g.lineWidth = 1;
  g.beginPath(); g.moveTo(0, 8); g.lineTo(8, 0); g.stroke();
  ctx.fillStyle = ctx.createPattern(p, 'repeat')!;
  ctx.beginPath();
  for (const poly of polys) for (const ring of poly) {
    ring.forEach(([x, y], i) => {
      const px = (x - f.origin_x) * s, py = c.height - (y - f.origin_y) * s;
      if (i) ctx.lineTo(px, py); else ctx.moveTo(px, py);
    });
    ctx.closePath();
  }
  ctx.fill('evenodd');
  return c;
}

// Raster textures are cached by their inputs: deck re-uploads a texture when the image changes.
const cache = new WeakMap<object, Map<string, HTMLCanvasElement | null>>();
function cached(owner: object, key: string, make: () => HTMLCanvasElement | null): HTMLCanvasElement | null {
  let m = cache.get(owner);
  if (!m) { m = new Map(); cache.set(owner, m); }
  if (!m.has(key)) m.set(key, make());
  return m.get(key)!;
}

export const CAM_GLYPH: Record<string, string> = { circle: '●', triangle: '▲', square: '■' };

export function floorLayers(o: FloorLayerOpts): Layer[] {
  const { pl, floor: f, show } = o;
  const ll = (x: number, y: number) => toLngLat(pl, x, y);
  const ringLL = (ring: number[][]) => ring.map(([x, y]) => ll(x, y));
  const layers: Layer[] = [];

  layers.push(new PolygonLayer({
    id: 'floor-bounds',
    data: [[[f.origin_x, f.origin_y], [f.origin_x + f.width_m, f.origin_y], [f.origin_x + f.width_m, f.origin_y + f.height_m], [f.origin_x, f.origin_y + f.height_m]]],
    getPolygon: (r: number[][]) => ringLL(r),
    getFillColor: [255, 255, 255, 255],
    getLineColor: [210, 210, 210, 255],
    lineWidthUnits: 'pixels',
    getLineWidth: 1,
    stroked: true,
  }));

  layers.push(new PolygonLayer({
    id: 'walkable',
    data: geomPolys(f.walkable),
    getPolygon: (p: number[][][]) => p.map(ringLL),
    getFillColor: rgba('#f4f4f4'),
    stroked: false,
    updateTriggers: { getPolygon: [pl] },
  }));

  if (show.plan && o.plan && f.plan?.transform) {
    layers.push(new BitmapLayer({
      id: 'plan',
      image: o.plan,
      bounds: planBounds(pl, f.plan.transform, f.plan.width_px, f.plan.height_px) as never,
      opacity: 0.35,
    }));
  }

  if (show.fov) {
    layers.push(new PolygonLayer({
      id: 'fov',
      data: f.cameras.flatMap((c) => geomPolys(c.fov).map((p) => ({ c, p }))),
      getPolygon: (d: { p: number[][][] }) => d.p.map(ringLL),
      getFillColor: (d: { c: Camera }) => (d.c.id === o.highlightCamera ? [37, 125, 224, 40] : [120, 120, 120, 20]),
      getLineColor: [90, 90, 90, 150],
      lineWidthUnits: 'pixels',
      getLineWidth: 1,
      stroked: true,
      updateTriggers: { getFillColor: [o.highlightCamera] },
    }));
  }

  if (show.blind && o.coverage) {
    const img = cached(o.coverage, 'blind', () => blindCanvas(f, o.coverage!));
    if (img) {
      layers.push(new BitmapLayer({ id: 'blind', image: img, bounds: rectBounds(pl, f.origin_x, f.origin_y, f.width_m, f.height_m) as never }));
    }
  }

  if (show.quality && o.quality) {
    const q = o.quality, g = q.grid;
    const img = cached(q, 'q', () => toCanvas(rasterize(g.nx, g.ny, q.cells.map((c) => [c[0], c[1], c[4]] as [number, number, string]), (b) => QUALITY[b as 'good'].color)));
    layers.push(new BitmapLayer({
      id: 'quality', image: img!, textureParameters: NEAREST,
      bounds: rectBounds(pl, g.origin_x, g.origin_y, g.nx * g.cell_m, g.ny * g.cell_m) as never,
    }));
  } else if (show.heat && o.heat && o.heat.size) {
    const nx = Math.ceil(f.width_m / f.cell_m), ny = Math.ceil(f.height_m / f.cell_m);
    layers.push(new BitmapLayer({
      id: 'heat', image: toCanvas(heatRaster(nx, ny, o.heat, o.heatMax ?? 1)), textureParameters: NEAREST,
      bounds: rectBounds(pl, f.origin_x, f.origin_y, nx * f.cell_m, ny * f.cell_m) as never,
    }));
  }

  if (show.zones) {
    layers.push(new PathLayer({
      id: 'zones',
      data: f.zones.flatMap((z) => geomPolys(z.geometry).flatMap((p) => p)),
      getPath: (r: number[][]) => ringLL(r),
      getColor: rgba('#b5b5b5'),
      widthUnits: 'pixels',
      getWidth: 1,
    }));
  }

  layers.push(new PathLayer({
    id: 'walls',
    data: geomLines(f.walls),
    getPath: (l: number[][]) => ringLL(l),
    getColor: rgba(WALL),
    widthUnits: 'pixels',
    getWidth: 2,
    capRounded: true,
    jointRounded: true,
  }));

  // Cameras: a heading tick, then a status glyph (shape and hue, REQ-009-5) with a white ring.
  const tick = Math.max(0.8, Math.min(f.width_m, f.height_m) * 0.04);
  layers.push(new LineLayer({
    id: 'cam-heading',
    data: f.cameras.filter((c) => c.pose),
    getSourcePosition: (c: Camera) => ll(c.position.x, c.position.y),
    getTargetPosition: (c: Camera) => {
      const a = (c.pose!.yaw_deg * Math.PI) / 180;
      return ll(c.position.x + tick * Math.cos(a), c.position.y + tick * Math.sin(a));
    },
    getColor: rgba(INK),
    widthUnits: 'pixels',
    getWidth: 2,
  }));
  layers.push(new TextLayer({
    id: 'cams',
    data: f.cameras,
    getPosition: (c: Camera) => ll(c.position.x, c.position.y),
    getText: (c: Camera) => CAM_GLYPH[camStatus(c)?.shape ?? 'circle'],
    getColor: (c: Camera) => rgba(camStatus(c)?.color ?? INK),
    getSize: (c: Camera) => (c.id === o.highlightCamera ? 22 : 16),
    characterSet: '●▲■',
    fontFamily: 'system-ui, "Segoe UI Symbol", sans-serif',
    fontSettings: { sdf: true, fontSize: 64, buffer: 8 },
    outlineWidth: 0.25,
    outlineColor: [255, 255, 255, 255],
    getTextAnchor: 'middle',
    getAlignmentBaseline: 'center',
    updateTriggers: { getSize: [o.highlightCamera], getColor: [f.cameras.map((c) => c.health?.status).join()] },
  }));

  if (o.pin) {
    layers.push(new TextLayer({
      id: 'pin',
      data: [o.pin],
      getPosition: (p: [number, number]) => ll(p[0], p[1]),
      getText: () => '◆',
      getColor: [37, 125, 224, 255],
      getSize: 22,
      characterSet: '◆',
      fontSettings: { sdf: true, fontSize: 64, buffer: 8 },
      outlineWidth: 0.25,
      outlineColor: [255, 255, 255, 255],
      getTextAnchor: 'middle',
      getAlignmentBaseline: 'center',
    }));
  }

  if (show.zones) {
    const labels = f.zones.flatMap((z) => {
      const ring = geomPolys(z.geometry)[0]?.[0];
      if (!ring) return [];
      const [cx, cy] = ringCentroid(ring);
      const extra = o.zoneText?.get(z.id);
      return [{ pos: ll(cx, cy), text: extra ? `${z.name}\n${extra}` : z.name }];
    });
    layers.push(new TextLayer({
      id: 'zone-labels',
      data: labels,
      getPosition: (d: { pos: [number, number] }) => d.pos,
      getText: (d: { text: string }) => d.text,
      getColor: rgba(INK),
      getSize: 12,
      fontWeight: 600,
      characterSet: 'auto',
      fontFamily: 'system-ui, "Segoe UI", sans-serif',
      fontSettings: { sdf: true, fontSize: 48, buffer: 6 },
      outlineWidth: 0.3,
      outlineColor: [255, 255, 255, 230],
      lineHeight: 1.25,
      getTextAnchor: 'middle',
      getAlignmentBaseline: 'center',
    }));
  }
  return layers;
}
