// Floor editor (REQ-018-6, replaces floor.html; SPEC-016 REQ-016-10). Walls and zones are one
// document saved with the version it was read at; a 409 means someone else saved first. Plan
// images are georeferenced by point pairs, previewed as a dry run. Imports only convert: their
// walls and zones are added to the document here. The surface is a canvas in floor metres.
// The campus level (footprints, outdoor zones, paths, floor placement) comes with SPEC-019.
import { useCallback, useEffect, useReducer, useRef } from 'react';
import { Link, useNavigate, useParams } from 'react-router';
import { useQueryClient } from '@tanstack/react-query';
import { ApiError, api, enc } from '../api/client';
import { floorRefs } from '../api/hooks';
import type { ControlPoint, EditZone, Floor, Geometry, GeometrySaved, GeorefFit, ImportResult, Problem, Wall } from '../api/types';
import { useSite } from '../auth/site';
import {
  cutDoor, distSeg, geomPolys, inRing, nextId, polygonProblems, ringArea, ringCentroid, round3, snap as snapPoint, snapTargets, worstPoint, type XY,
} from '../lib/geometry';
import { fmt } from '../lib/format';
import { ACCENT, ACCENT_DARK as SEL, CRIT, WARN } from '../lib/palette';

const BAD = CRIT.color;
const KINDS = ['entrance', 'corridor', 'hall', 'cafeteria', 'study', 'office', 'other'];
const HIT = 9;
const SNAP = 10;
type Tool = 'select' | 'wall' | 'door' | 'zone' | 'georef';

interface ViewT { s: number; X: (x: number) => number; Y: (y: number) => number; inv: (px: number, py: number) => XY }
interface Cam { zoom: number; x: number; y: number }
interface Fit extends GeorefFit { idx: number[] }

interface St {
  floorId: string; floor: Floor | null; geom: Geometry | null; dirty: boolean; tool: Tool;
  sel: { type: 'wall' | 'zone'; i: number } | null;
  drag: null | { type: 'end'; i: number; end: number; moved: boolean } | { type: 'vert'; i: number; k: number; moved: boolean }
    | { type: 'pan'; x: number; y: number; px: number; py: number } | { type: 'gpt'; i: number; moved: boolean };
  draft: null | { a: XY } | { pts: XY[] };
  cursor: XY | null; shift: boolean;
  cams: { floor: Cam; image: Cam }; view: ViewT | null; mode: 'floor' | 'image';
  planImg: HTMLImageElement | null;
  georef: { points: ControlPoint[]; fit: Fit | null; err: string; pick: number; sel: number; seq: number; timer: number; kind: 'similarity' | 'affine'; preview: boolean };
  problems: Problem[]; warnings: string[];
  importFile: File | null; importRes: ImportResult | null; importErr: { message: string; layers: Record<string, number> | null } | null;
  units: string; doorW: number; showPlan: boolean; showFov: boolean;
  status: string; banner: null | { kind: 'warn' | 'conflict'; lines: string[] };
}

const fresh = (): St['georef'] => ({ points: [], fit: null, err: '', pick: -1, sel: -1, seq: 0, timer: 0, kind: 'similarity', preview: false });

export default function FloorEditor() {
  const { floorId } = useParams();
  const nav = useNavigate();
  const qc = useQueryClient();
  const { sites } = useSite();
  const refs = floorRefs(sites);
  const [, rerender] = useReducer((n: number) => n + 1, 0);
  const canvas = useRef<HTMLCanvasElement>(null);
  const S = useRef<St>({
    floorId: '', floor: null, geom: null, dirty: false, tool: 'select', sel: null, drag: null, draft: null, cursor: null, shift: false,
    cams: { floor: { zoom: 1, x: 0, y: 0 }, image: { zoom: 1, x: 0, y: 0 } }, view: null, mode: 'floor', planImg: null,
    georef: fresh(), problems: [], warnings: [], importFile: null, importRes: null, importErr: null, units: '', doorW: 0.9,
    showPlan: true, showFov: true, status: '', banner: null,
  }).current;

  const draw = useCallback(() => { if (canvas.current) drawAll(canvas.current, S); }, [S]);
  const update = useCallback(() => { rerender(); draw(); }, [draw]);
  const status = (m: string) => { S.status = m; update(); };
  const floorURL = (p = '') => `/v1/floors/${enc(S.floorId)}${p}`;

  const viewMode = (): 'floor' | 'image' => (S.tool === 'georef' && S.planImg && S.georef.pick < 0 && !S.georef.preview ? 'image' : 'floor');

  const loadPlanImage = useCallback(() => {
    const p = S.floor?.plan;
    S.planImg = null;
    if (!p) return;
    const id = S.floorId;
    api.blob(`${`/v1/floors/${enc(id)}`}/plan/image?v=${enc(p.updated_at)}`).then((b) => {
      const img = new Image();
      img.onload = () => { if (S.floorId === id) { S.planImg = img; S.mode = viewMode(); update(); } };
      img.src = b.url;
    }).catch(() => {});
  }, [S, update]); // eslint-disable-line react-hooks/exhaustive-deps

  async function loadFloor(id: string) {
    let floor: Floor, geom: Geometry;
    try {
      [floor, geom] = await Promise.all([api.get<Floor>(`/v1/floors/${enc(id)}`), api.get<Geometry>(`/v1/floors/${enc(id)}/geometry`)]);
    } catch (e) { status(`Could not load floor: ${(e as Error).message}`); return; }
    Object.assign(S, {
      floorId: id, floor, geom, dirty: false, sel: null, draft: null, problems: [], warnings: [], banner: null,
      cams: { floor: { zoom: 1, x: 0, y: 0 }, image: { zoom: 1, x: 0, y: 0 } }, georef: fresh(), importRes: null, importErr: null, status: '',
    });
    if (floor.plan?.points) S.georef.points = JSON.parse(JSON.stringify(floor.plan.points));
    if (floor.plan?.kind) S.georef.kind = floor.plan.kind;
    loadPlanImage();
    if (S.georef.points.length) scheduleFit();
    S.mode = viewMode();
    update();
  }

  async function refreshFloor() {
    try { S.floor = await api.get<Floor>(floorURL()); } catch (e) { S.status = `Could not refresh: ${(e as Error).message}`; }
    update();
  }

  useEffect(() => { if (floorId) void loadFloor(floorId); }, [floorId]); // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.target as HTMLElement).matches('input, select, textarea')) return;
      if (e.key === 'Shift') { S.shift = true; draw(); return; }
      if (e.key === 'Escape') { S.draft = null; S.georef.pick = -1; S.mode = viewMode(); update(); return; }
      if (e.key === 'Enter' && S.tool === 'zone') { closeZone(); return; }
      if (e.key === 'Backspace' && S.tool === 'zone' && S.draft && 'pts' in S.draft && S.draft.pts.length) { S.draft.pts.pop(); draw(); e.preventDefault(); return; }
      if ((e.key === 'Delete' || e.key === 'Backspace') && S.mode === 'image' && S.georef.sel >= 0) { removePoint(S.georef.sel); e.preventDefault(); return; }
      if ((e.key === 'Delete' || e.key === 'Backspace') && S.sel) { deleteSelection(); e.preventDefault(); }
      // keyboard pan and zoom of the surface (REQ-018-10)
      const cam = S.cams[S.mode], step = 40;
      const pan: Record<string, [number, number]> = { ArrowLeft: [step, 0], ArrowRight: [-step, 0], ArrowUp: [0, S.mode === 'image' ? step : -step], ArrowDown: [0, S.mode === 'image' ? -step : step] };
      if (pan[e.key] && document.activeElement === canvas.current) { cam.x += pan[e.key][0]; cam.y += pan[e.key][1]; draw(); e.preventDefault(); }
      if ((e.key === '+' || e.key === '=' || e.key === '-') && document.activeElement === canvas.current) {
        cam.zoom = Math.max(0.5, Math.min(40, cam.zoom * (e.key === '-' ? 1 / 1.25 : 1.25))); draw();
      }
    };
    const onKeyUp = (e: KeyboardEvent) => { if (e.key === 'Shift') { S.shift = false; draw(); } };
    const onLeave = (e: BeforeUnloadEvent) => { if (S.dirty) e.preventDefault(); };
    const ro = new ResizeObserver(() => draw());
    if (canvas.current) ro.observe(canvas.current);
    const c = canvas.current!;
    const wheel = (e: WheelEvent) => onWheel(e);
    c.addEventListener('wheel', wheel, { passive: false });
    window.addEventListener('keydown', onKey);
    window.addEventListener('keyup', onKeyUp);
    window.addEventListener('beforeunload', onLeave);
    return () => {
      c.removeEventListener('wheel', wheel);
      window.removeEventListener('keydown', onKey); window.removeEventListener('keyup', onKeyUp); window.removeEventListener('beforeunload', onLeave);
      ro.disconnect(); clearTimeout(S.georef.timer);
    };
  }, []); // eslint-disable-line react-hooks/exhaustive-deps

  function setTool(t: Tool) {
    S.tool = t; S.draft = null; S.georef.pick = -1; S.mode = viewMode(); update();
  }

  function markDirty(structural: boolean) {
    if (structural) S.problems = [];
    S.dirty = true;
    update();
  }

  function onWheel(e: WheelEvent) {
    e.preventDefault();
    if (!S.view || !canvas.current) return;
    const cam = S.cams[S.mode];
    const r = canvas.current.getBoundingClientRect();
    const px = e.clientX - r.left, py = e.clientY - r.top;
    const [wx, wy] = S.view.inv(px, py);
    cam.zoom = Math.max(0.5, Math.min(40, cam.zoom * Math.exp(-e.deltaY * 0.0015)));
    const v = makeView(S, r.width, r.height);
    cam.x += px - v.X(wx);
    cam.y += S.mode === 'image' ? py - v.Y(wy) : -(py - v.Y(wy));
    draw();
  }

  // ---- hit tests ----
  const snapAt = (px: number, py: number, anchor: XY | null = null, skip?: string) =>
    snapPoint(S.view!.inv(px, py), [px, py], snapTargets(S.geom!.walls, S.geom!.zones), (x, y) => [S.view!.X(x), S.view!.Y(y)], SNAP, anchor, S.shift, skip);
  function hitWall(px: number, py: number) {
    const v = S.view!;
    let best = -1, bd = HIT, bt = 0;
    S.geom!.walls.forEach((w, i) => { const { d, t } = distSeg(px, py, v.X(w[0]), v.Y(w[1]), v.X(w[2]), v.Y(w[3])); if (d < bd) { bd = d; best = i; bt = t; } });
    return best < 0 ? null : { i: best, t: bt };
  }
  function hitEnd(px: number, py: number) {
    const v = S.view!;
    const order = [...(S.sel?.type === 'wall' ? [S.sel.i] : []), ...S.geom!.walls.keys()];
    for (const i of order) {
      const w = S.geom!.walls[i];
      for (const end of [0, 1]) if (Math.hypot(v.X(w[2 * end]) - px, v.Y(w[2 * end + 1]) - py) < HIT) return { i, end };
    }
    return null;
  }
  function hitVert(px: number, py: number) {
    if (S.sel?.type !== 'zone') return null;
    const v = S.view!, z = S.geom!.zones[S.sel.i];
    for (let k = 0; k < z.polygon.length; k++) if (Math.hypot(v.X(z.polygon[k][0]) - px, v.Y(z.polygon[k][1]) - py) < HIT) return { i: S.sel.i, k };
    return null;
  }
  function hitZone(px: number, py: number) {
    const [x, y] = S.view!.inv(px, py);
    for (let i = S.geom!.zones.length - 1; i >= 0; i--) if (inRing(S.geom!.zones[i].polygon, x, y)) return i;
    return -1;
  }

  // ---- pointer ----
  const pos = (e: React.PointerEvent | React.MouseEvent): XY => { const r = canvas.current!.getBoundingClientRect(); return [e.clientX - r.left, e.clientY - r.top]; };
  function startPan(e: React.PointerEvent, px: number, py: number) {
    const cam = S.cams[S.mode];
    S.drag = { type: 'pan', x: cam.x, y: cam.y, px, py };
    canvas.current!.setPointerCapture(e.pointerId);
  }
  function onDown(e: React.PointerEvent) {
    if (!S.view || !S.geom) return;
    canvas.current!.focus();
    const [px, py] = pos(e);
    S.shift = e.shiftKey;
    if (e.button === 1 || (e.button === 0 && e.altKey && !(S.sel?.type === 'zone' && hitVert(px, py)))) { startPan(e, px, py); return; }
    if (e.button !== 0) return;
    if (S.mode === 'image') { downImage(e, px, py); return; }
    if (S.georef.pick >= 0) {
      const { p } = snapAt(px, py);
      S.georef.points[S.georef.pick].floor = { x: p[0], y: p[1] };
      S.georef.pick = -1;
      S.mode = viewMode();
      scheduleFit(); update();
      return;
    }
    switch (S.tool) {
      case 'wall': clickWall(px, py); break;
      case 'zone': clickZone(px, py); break;
      case 'door': clickDoor(px, py); break;
      default: downSelect(e, px, py);
    }
  }
  function downSelect(e: React.PointerEvent, px: number, py: number) {
    const vert = hitVert(px, py);
    if (vert) { if (e.altKey) return; S.drag = { type: 'vert', ...vert, moved: false }; canvas.current!.setPointerCapture(e.pointerId); return; }
    const end = hitEnd(px, py);
    if (end) { S.sel = { type: 'wall', i: end.i }; S.drag = { type: 'end', ...end, moved: false }; canvas.current!.setPointerCapture(e.pointerId); update(); return; }
    const w = hitWall(px, py);
    if (w) { S.sel = { type: 'wall', i: w.i }; update(); return; }
    const z = hitZone(px, py);
    if (z >= 0) { S.sel = { type: 'zone', i: z }; update(); return; }
    S.sel = null;
    rerender();
    startPan(e, px, py);
  }
  function clickWall(px: number, py: number) {
    const d = S.draft && 'a' in S.draft ? S.draft : null;
    if (!d) { S.draft = { a: snapAt(px, py).p }; draw(); return; }
    const b = snapAt(px, py, d.a).p;
    if (Math.hypot(b[0] - d.a[0], b[1] - d.a[1]) >= 0.01) {
      S.geom!.walls.push([d.a[0], d.a[1], b[0], b[1]]);
      S.sel = { type: 'wall', i: S.geom!.walls.length - 1 };
      S.draft = { a: b };
      markDirty(true);
      return;
    }
    draw();
  }
  function clickZone(px: number, py: number) {
    if (!S.draft || !('pts' in S.draft)) S.draft = { pts: [] };
    const d = S.draft as { pts: XY[] };
    const v = S.view!;
    if (d.pts.length >= 3 && Math.hypot(v.X(d.pts[0][0]) - px, v.Y(d.pts[0][1]) - py) < HIT) { closeZone(); return; }
    d.pts.push(snapAt(px, py, d.pts[d.pts.length - 1] ?? null).p);
    draw();
  }
  function closeZone() {
    const d = S.draft && 'pts' in S.draft ? S.draft : null;
    if (!d || d.pts.length < 3) return;
    const probs = polygonProblems(d.pts);
    if (probs.length) { status(probs[0]); return; }
    const { id, n } = nextId('zone', S.geom!.zones.map((z) => z.id));
    S.geom!.zones.push({ id, name: `Zone ${n}`, kind: 'other', capacity: 0, polygon: d.pts });
    S.draft = null;
    S.sel = { type: 'zone', i: S.geom!.zones.length - 1 };
    setTool('select');
    markDirty(true);
    setTimeout(() => { const el = document.querySelector<HTMLInputElement>('#sel-body [data-f="name"]'); if (el) { el.focus(); el.select(); } }, 0);
  }
  function clickDoor(px: number, py: number) {
    const h = hitWall(px, py);
    if (!h) { status('Click on a wall to cut a door.'); return; }
    const r = cutDoor(S.geom!.walls[h.i], h.t, S.doorW);
    if ('error' in r) { status(r.error); return; }
    S.geom!.walls.splice(h.i, 1, ...r.pieces);
    S.sel = null;
    S.status = `Cut a ${fmt(S.doorW, 2)} m door.`;
    markDirty(true);
  }
  function onMove(e: React.PointerEvent) {
    const [px, py] = pos(e);
    S.cursor = [px, py];
    S.shift = e.shiftKey;
    const d = S.drag;
    if (!d) { if (S.tool !== 'select' || S.mode === 'image') draw(); return; }
    if (d.type === 'pan') {
      const cam = S.cams[S.mode];
      cam.x = d.x + px - d.px;
      cam.y = S.mode === 'image' ? d.y + py - d.py : d.y - (py - d.py);
      draw();
      return;
    }
    if (d.type === 'gpt') {
      const [u, v] = S.view!.inv(px, py);
      S.georef.points[d.i].source = { x: round3(u), y: round3(v) };
      d.moved = true;
      draw();
      return;
    }
    if (d.type === 'end') {
      const w = S.geom!.walls[d.i];
      const other: XY = [w[2 * (1 - d.end)], w[2 * (1 - d.end) + 1]];
      const { p } = snapAt(px, py, other, `w${d.i}:${d.end}`);
      w[2 * d.end] = p[0]; w[2 * d.end + 1] = p[1];
    } else {
      const { p } = snapAt(px, py, null, `z${d.i}:${d.k}`);
      S.geom!.zones[d.i].polygon[d.k] = p;
    }
    if (!d.moved) { d.moved = true; S.dirty = true; rerender(); }
    draw();
  }
  function onUp() {
    const d = S.drag;
    S.drag = null;
    if (d?.type === 'gpt' && d.moved) { scheduleFit(); update(); }
    if ((d?.type === 'end' || d?.type === 'vert') && d.moved) markDirty(false);
  }
  function onDblClick(e: React.MouseEvent) {
    if (S.mode !== 'floor' || S.tool !== 'select' || S.sel?.type !== 'zone') return;
    const [px, py] = pos(e);
    const v = S.view!, z = S.geom!.zones[S.sel.i], n = z.polygon.length;
    for (let k = 0; k < n; k++) {
      const a = z.polygon[k], b = z.polygon[(k + 1) % n];
      if (distSeg(px, py, v.X(a[0]), v.Y(a[1]), v.X(b[0]), v.Y(b[1])).d < HIT) {
        const [x, y] = v.inv(px, py);
        z.polygon.splice(k + 1, 0, [round3(x), round3(y)]);
        markDirty(false);
        return;
      }
    }
  }
  function deleteSelection() {
    if (!S.sel) return;
    if (S.sel.type === 'wall') S.geom!.walls.splice(S.sel.i, 1); else S.geom!.zones.splice(S.sel.i, 1);
    S.sel = null;
    markDirty(true);
  }

  // ---- georeferencing (REQ-016-3) ----
  function downImage(e: React.PointerEvent, px: number, py: number) {
    const v = S.view!, pts = S.georef.points;
    for (let i = 0; i < pts.length; i++) {
      if (Math.hypot(v.X(pts[i].source.x) - px, v.Y(pts[i].source.y) - py) < HIT) {
        S.georef.sel = i;
        S.drag = { type: 'gpt', i, moved: false };
        canvas.current!.setPointerCapture(e.pointerId);
        update();
        return;
      }
    }
    const [u, w] = v.inv(px, py);
    if (u < 0 || w < 0 || u > S.planImg!.width || w > S.planImg!.height) { startPan(e, px, py); return; }
    pts.push({ source: { x: round3(u), y: round3(w) }, floor: null });
    S.georef.sel = pts.length - 1;
    update();
    setTimeout(() => document.querySelector<HTMLInputElement>(`#georef-points input[data-i="${pts.length - 1}"][data-c="x"]`)?.focus(), 0);
  }
  function removePoint(i: number) { S.georef.points.splice(i, 1); S.georef.sel = -1; scheduleFit(); update(); }
  function completePoints() {
    const idx: number[] = [], pts: ControlPoint[] = [];
    S.georef.points.forEach((p, i) => { if (p.floor && Number.isFinite(p.floor.x) && Number.isFinite(p.floor.y)) { idx.push(i); pts.push(p); } });
    return { idx, pts };
  }
  function scheduleFit() { clearTimeout(S.georef.timer); S.georef.timer = window.setTimeout(() => void runFit(), 250); }
  async function runFit() {
    const g = S.georef, seq = ++g.seq;
    const { idx, pts } = completePoints();
    const need = g.kind === 'affine' ? 3 : 2;
    if (pts.length < need) {
      g.fit = null; g.err = `${need - pts.length} more point${need - pts.length > 1 ? 's' : ''} with a floor position needed.`;
      update();
      return;
    }
    try {
      const fit = await api.send<GeorefFit>('PUT', floorURL('/plan/georef'), { transform: g.kind, points: pts, dry_run: true });
      if (seq !== g.seq) return;
      g.fit = { ...fit, idx }; g.err = '';
    } catch (e) {
      if (seq !== g.seq) return;
      g.fit = null; g.err = (e as Error).message;
    }
    update();
  }
  async function saveGeoref() {
    const { pts } = completePoints();
    try {
      const fit = await api.send<GeorefFit>('PUT', floorURL('/plan/georef'), { transform: S.georef.kind, points: pts });
      S.status = `Georeference saved: RMS error ${fmt(fit.rms_error_m, 2)} m.`;
      await refreshFloor();
      void qc.invalidateQueries({ queryKey: ['floor', S.floorId] });
    } catch (e) { status(`Could not save the georeference: ${(e as Error).message}`); }
  }

  // ---- plan upload (REQ-016-2) ----
  async function uploadPlan(file: File) {
    if (file.size > 20 * 1024 * 1024) { status('The image is larger than 20 MB.'); return; }
    status('Uploading…');
    try {
      const meta = await api.send<{ width_px: number; height_px: number }>('POST', floorURL('/plan'), file);
      S.status = `Plan uploaded: ${meta.width_px} × ${meta.height_px} px. Now georeference it.`;
      S.floor = await api.get<Floor>(floorURL());
      S.georef.points = []; S.georef.fit = null;
      loadPlanImage();
      setTool('georef');
    } catch (e) { status(`Upload failed: ${e instanceof ApiError && e.status === 413 ? 'the file is larger than 20 MB' : (e as Error).message}`); }
  }

  // ---- import (REQ-016-4, REQ-016-5) ----
  async function runImport(layers: string[] | null) {
    const f = S.importFile;
    if (!f) return;
    const format = /\.dxf$/i.test(f.name) ? 'dxf' : 'geojson';
    const q = new URLSearchParams({ format });
    if (format === 'dxf' && S.units) q.set('units', S.units);
    if (layers) q.set('layers', layers.join(','));
    S.importRes = null; S.importErr = null;
    status(`Importing ${f.name}…`);
    try {
      S.importRes = await (await api.req(`${floorURL('/import')}?${q}`, { method: 'POST', body: f })).json() as ImportResult;
    } catch (e) {
      S.importErr = { message: (e as Error).message, layers: e instanceof ApiError && e.status === 422 ? (e.body.layers as Record<string, number>) : null };
    }
    status('');
  }
  function applyImportWalls(replace: boolean) {
    const r = S.importRes!;
    S.geom!.walls = replace ? r.walls.map((w) => [...w] as Wall) : S.geom!.walls.concat(r.walls.map((w) => [...w] as Wall));
    S.sel = null;
    S.status = `${r.walls.length} walls ${replace ? 'replace the old ones' : 'added'}. Save to keep them.`;
    markDirty(true);
  }
  function applyImportZones() {
    const r = S.importRes!;
    const ids = new Set(S.geom!.zones.map((z) => z.id));
    for (const z of r.zones) {
      let id = z.id, n = 2;
      while (ids.has(id)) id = `${z.id}-${n++}`;
      ids.add(id);
      S.geom!.zones.push({ ...z, id, polygon: z.polygon.map((p) => [...p] as XY) });
    }
    S.status = `${r.zones.length} zones added. Save to keep them.`;
    markDirty(true);
  }

  // ---- save (REQ-016-6) ----
  async function save() {
    const g = S.geom!;
    status('Saving…');
    let r: Response;
    let body: Record<string, unknown>;
    try {
      r = await api.raw(floorURL('/geometry'), { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ version: g.version, walls: g.walls, zones: g.zones }) });
      body = await r.json().catch(() => ({}));
    } catch (e) { status(`Could not save: ${(e as Error).message}`); return; }
    if (r.ok) {
      const b = body as unknown as GeometrySaved;
      g.version = b.version;
      S.dirty = false; S.problems = []; S.warnings = b.warnings ?? [];
      const c = b.change;
      S.status = `Saved as version ${b.version}: ${c.walls_after} walls, zones +${c.zones_added} −${c.zones_removed} ~${c.zones_changed}; ${b.fovs_recomputed} camera views recomputed.`;
      S.banner = S.warnings.length ? { kind: 'warn', lines: S.warnings } : null;
      await refreshFloor();
      void qc.invalidateQueries();
      return;
    }
    if (r.status === 409) { S.status = ''; S.banner = { kind: 'conflict', lines: [] }; update(); return; }
    if (r.status === 400 && Array.isArray(body.problems)) {
      S.problems = body.problems as Problem[];
      status(`Not saved: ${S.problems.length} problem${S.problems.length > 1 ? 's' : ''} to fix.`);
      return;
    }
    status(`Not saved: ${(body.error as string) || r.status}`);
  }

  // ---- render ----
  const g = S.geom, p = S.floor?.plan, gr = S.georef, fit = gr.fit;
  const worst = worstPoint(fit);
  const errOf = new Map<number, number>();
  if (fit) fit.idx.forEach((i, k) => errOf.set(i, fit.errors_m[k]));
  const sel = S.sel && g && ((S.sel.type === 'wall' && g.walls[S.sel.i]) || (S.sel.type === 'zone' && g.zones[S.sel.i])) ? S.sel : null;

  return (
    <div className="shell" style={{ minHeight: 0 }}>
      <div className="toolbar" style={{ padding: '8px 12px 0' }}>
        <Link to={S.floorId ? `/floors/${enc(S.floorId)}` : '/floors'}>← Map</Link>
        <strong>Floor editor</strong>
        <label>Floor{' '}
          <select value={S.floorId} onChange={(e) => { if (S.dirty && !confirm('Discard the unsaved changes to this floor?')) return; nav(`/editor/${enc(e.target.value)}`); }}>
            {refs.map((r) => <option key={r.id} value={r.id}>{r.siteName} › {r.buildingName} › {r.name}</option>)}
          </select>
        </label>
        <div className="seg" role="tablist" aria-label="Tool">
          {(['select', 'wall', 'door', 'zone', 'georef'] as Tool[]).map((t) => (
            <button key={t} role="tab" aria-selected={S.tool === t} className={S.tool === t ? 'on' : ''} onClick={() => setTool(t)}>
              {{ select: 'Select', wall: 'Wall', door: 'Door', zone: 'Zone', georef: 'Georeference' }[t]}
            </button>
          ))}
        </div>
        <button className="primary" disabled={!S.dirty} onClick={() => void save()}>Save</button>
        <span className="muted" role="status">{S.status}</span>
      </div>
      {S.banner && (
        <div className="banner" role="alert" style={{ margin: '8px 12px 0' }}>
          {S.banner.kind === 'warn'
            ? S.banner.lines.map((w) => <p key={w}><span style={{ color: WARN.color }} aria-hidden="true">{WARN.icon}</span> {WARN.label}: {w}</p>)
            : <>
              <p><span style={{ color: CRIT.color }} aria-hidden="true">{CRIT.icon}</span> Someone else saved this floor while you were editing. Reloading shows their version and discards your changes.</p>
              <button onClick={() => { S.dirty = false; void loadFloor(S.floorId); }}>Reload the floor</button>
            </>}
        </div>
      )}
      <div className="split">
        <div className="mapcol">
          <canvas ref={canvas} className="surface" tabIndex={0} aria-label="Floor geometry editor: walls, zones and cameras. Arrow keys pan, plus and minus zoom."
            onPointerDown={onDown} onPointerMove={onMove} onPointerUp={onUp}
            onPointerLeave={() => { S.cursor = null; draw(); }} onDoubleClick={onDblClick}
            onContextMenu={(e) => { e.preventDefault(); S.draft = null; draw(); }} />
          <div className="hintrow">
            {S.tool === 'door' && <label>Door width <input type="number" value={S.doorW} min={0.3} max={10} step={0.05} onChange={(e) => { S.doorW = Number(e.target.value); rerender(); }} /> m</label>}
            <p className="muted hint">{hintText(S)}</p>
          </div>
        </div>
        <aside className="panel">
          {g && (
            <section className="card">
              <h2>Floor <span className="muted">{g.grid.width_m} × {g.grid.height_m} m</span></h2>
              <div className="kv"><span>Walls</span><b>{g.walls.length}</b></div>
              <div className="kv"><span>Zones</span><b>{g.zones.length}</b></div>
              <div className="kv"><span>Version</span><b>{g.version}{S.dirty ? ' (unsaved changes)' : ''}</b></div>
              <label className="check"><input type="checkbox" checked={S.showPlan} onChange={(e) => { S.showPlan = e.target.checked; update(); }} /> Show plan image</label>
              <label className="check"><input type="checkbox" checked={S.showFov} onChange={(e) => { S.showFov = e.target.checked; update(); }} /> Show camera views</label>
            </section>
          )}
          {sel && g && (
            <section className="card">
              <h2>{sel.type === 'wall' ? 'Wall' : 'Zone'} {sel.i + 1}</h2>
              <div id="sel-body">
                {sel.type === 'wall' ? <WallForm w={g.walls[sel.i]} onChange={() => { S.dirty = true; update(); }} onCommit={() => markDirty(false)} />
                  : <ZoneForm z={g.zones[sel.i]} onChange={() => { S.dirty = true; update(); }} />}
                <div className="row"><button onClick={deleteSelection}>Delete {sel.type}</button></div>
              </div>
            </section>
          )}
          {S.problems.length > 0 && g && (
            <section className="card">
              <h2>Problems</h2>
              <ul className="problems">
                {S.problems.map((pr, n) => (
                  <li key={n} onClick={() => { if (pr.item === 'wall' || pr.item === 'zone') { S.sel = { type: pr.item, i: pr.index }; setTool('select'); } }}>
                    <span style={{ color: CRIT.color }} aria-hidden="true">{CRIT.icon}</span>{' '}
                    <b>{pr.item === 'wall' ? `Wall ${pr.index + 1}` : pr.item === 'zone' ? `Zone ${pr.index + 1}${g.zones[pr.index] ? ` (${g.zones[pr.index].name})` : ''}` : 'Floor'}</b>: {pr.message}
                  </li>
                ))}
              </ul>
            </section>
          )}
          <section className="card">
            <h2>Plan image</h2>
            <p className="muted">
              {p ? `${p.width_px} × ${p.height_px} px ${p.content_type.replace('image/', '').toUpperCase()}, ${p.transform ? `georeferenced (${p.kind}, RMS ${fmt(p.rms_error_m, 2)} m)` : 'not georeferenced yet'}.` : 'No plan image.'}
            </p>
            <label className="stack">Upload PNG or JPEG <input type="file" accept="image/png,image/jpeg" onChange={(e) => { const f = e.target.files?.[0]; e.target.value = ''; if (f) void uploadPlan(f); }} /></label>
          </section>
          {p && S.tool === 'georef' && (
            <section className="card">
              <h2>Georeference</h2>
              <p className="muted">Click a point on the plan, then type its floor position in metres or press <b>Pick</b> and click it on the floor.</p>
              <label className="stack">Transform
                <select value={gr.kind} onChange={(e) => { gr.kind = e.target.value as 'similarity' | 'affine'; scheduleFit(); rerender(); }}>
                  <option value="similarity">Similarity (scale, rotation; 2+ points)</option>
                  <option value="affine">Affine (stretched scans; 3+ points)</option>
                </select>
              </label>
              <table className="pts">
                <thead><tr><th>#</th><th>Plan px</th><th>Floor x, y (m)</th><th>Error</th><th /></tr></thead>
                <tbody id="georef-points">
                  {gr.points.map((pt, i) => (
                    <tr key={i} className={i === gr.sel ? 'sel' : ''} onClick={(e) => { if ((e.target as HTMLElement).closest('input, button')) return; gr.sel = i; update(); }}>
                      <td>{i + 1}</td><td>{Math.round(pt.source.x)}, {Math.round(pt.source.y)}</td>
                      <td className="xy">
                        <CoordInput i={i} c="x" v={pt.floor?.x} onCommit={(v) => setPointFloor(i, 'x', v)} />
                        <CoordInput i={i} c="y" v={pt.floor?.y} onCommit={(v) => setPointFloor(i, 'y', v)} />
                      </td>
                      <td>{errOf.has(i) ? `${fmt(errOf.get(i), 2)} m` : '–'}{i === worst && <span className="flag" title="Leaving this point out fits the others best"> <span style={{ color: WARN.color }} aria-hidden="true">{WARN.icon}</span> worst</span>}</td>
                      <td>
                        <button className="link" title="Click its position on the floor" onClick={() => { gr.pick = i; S.mode = viewMode(); update(); }}>Pick</button>
                        <button className="link" aria-label={`Remove point ${i + 1}`} onClick={() => removePoint(i)}>✕</button>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
              <div className="kv"><span>RMS error</span><b>{fit ? `${fmt(fit.rms_error_m, 2)} m` : '–'}</b></div>
              <p className="muted">{gr.err || (worst >= 0 ? `Point ${worst + 1} fits worst: check it, or remove it if it was mis-clicked.` : '')}</p>
              <label className="check"><input type="checkbox" checked={gr.preview} onChange={(e) => { gr.preview = e.target.checked; S.mode = viewMode(); update(); }} /> Preview on the floor</label>
              <button className="primary" disabled={!fit} onClick={() => void saveGeoref()} style={{ marginTop: 8 }}>Save georeference</button>
            </section>
          )}
          <section className="card">
            <h2>Import walls and zones</h2>
            <label className="stack">Units
              <select value={S.units} onChange={(e) => { S.units = e.target.value; rerender(); }}>
                <option value="">From the file</option><option value="mm">Millimetres</option><option value="cm">Centimetres</option>
                <option value="m">Metres</option><option value="in">Inches</option><option value="ft">Feet</option>
              </select>
            </label>
            <label className="stack">DXF or GeoJSON <input type="file" accept=".dxf,.geojson,.json" onChange={(e) => { const f = e.target.files?.[0]; e.target.value = ''; if (f) { S.importFile = f; void runImport(null); } }} /></label>
            <ImportPanel S={S} onLayers={(l) => void runImport(l)} onWalls={applyImportWalls} onZones={applyImportZones} />
          </section>
        </aside>
      </div>
    </div>
  );

  function setPointFloor(i: number, c: 'x' | 'y', v: number | null) {
    const pt = gr.points[i];
    const cur = pt.floor ?? { x: NaN, y: NaN };
    const next = { ...cur, [c]: v ?? NaN };
    // A half-typed position is kept (NaN for the missing coordinate) and left out of the fit.
    pt.floor = Number.isFinite(next.x) || Number.isFinite(next.y) ? next : null;
    scheduleFit();
    update();
  }
}

function CoordInput({ i, c, v, onCommit }: { i: number; c: 'x' | 'y'; v: number | undefined; onCommit: (v: number | null) => void }) {
  return (
    <input type="number" step="0.01" data-i={i} data-c={c} aria-label={`Point ${i + 1} floor ${c}`}
      defaultValue={v != null && Number.isFinite(v) ? v : ''} key={`${i}-${c}-${v}`}
      onBlur={(e) => { const n = parseFloat(e.target.value); onCommit(Number.isFinite(n) ? n : null); }}
      onKeyDown={(e) => { if (e.key === 'Enter') (e.target as HTMLInputElement).blur(); }} />
  );
}

function WallForm({ w, onChange, onCommit }: { w: Wall; onChange: () => void; onCommit: () => void }) {
  const lbl = ['From x', 'y', 'To x', 'y'];
  return (
    <>
      <div className="grid2">
        {w.map((val, k) => (
          <label key={k}>{lbl[k]} <input type="number" step="0.01" defaultValue={val} key={`${k}-${val}`}
            onChange={(e) => { const n = Number(e.target.value); if (Number.isFinite(n)) { w[k] = n; onChange(); } }} onBlur={onCommit} /></label>
        ))}
      </div>
      <div className="kv"><span>Length</span><b>{fmt(Math.hypot(w[2] - w[0], w[3] - w[1]), 2)} m</b></div>
    </>
  );
}

function ZoneForm({ z, onChange }: { z: EditZone; onChange: () => void }) {
  const probs = polygonProblems(z.polygon);
  return (
    <>
      <label className="stack">Name <input data-f="name" value={z.name} maxLength={200} onChange={(e) => { z.name = e.target.value; onChange(); }} /></label>
      <label className="stack">Id <input value={z.id} pattern="[a-z0-9-]{1,64}" title="lowercase letters, digits and hyphens" onChange={(e) => { z.id = e.target.value; onChange(); }} /></label>
      <div className="grid2">
        <label>Kind <select value={z.kind} onChange={(e) => { z.kind = e.target.value; onChange(); }}>{KINDS.map((k) => <option key={k}>{k}</option>)}</select></label>
        <label>Capacity <input type="number" min={0} max={100000} step={1} value={z.capacity} onChange={(e) => { z.capacity = Math.round(Number(e.target.value) || 0); onChange(); }} /></label>
      </div>
      <div className="kv"><span>Corners</span><b>{z.polygon.length}</b></div>
      <div className="kv"><span>Area</span><b>{fmt(ringArea(z.polygon), 1)} m²</b></div>
      {probs.map((m) => <p className="msg" key={m}><span style={{ color: WARN.color }} aria-hidden="true">{WARN.icon}</span> {m}</p>)}
      <p className="muted">Changing the id starts a new zone: its history stays with the old id.</p>
    </>
  );
}

function ImportPanel({ S, onLayers, onWalls, onZones }: { S: St; onLayers: (l: string[]) => void; onWalls: (replace: boolean) => void; onZones: () => void }) {
  const r = S.importRes, e = S.importErr;
  const picker = (counts: Record<string, number>, checked: string[]) => {
    const names = Object.keys(counts).sort((a, b) => counts[b] - counts[a]);
    return (
      <form onSubmit={(ev) => { ev.preventDefault(); onLayers([...new FormData(ev.currentTarget).keys()]); }}>
        <fieldset className="layerpick"><legend>Wall layers</legend>
          {names.map((n) => <label key={n}><input type="checkbox" name={n} defaultChecked={checked.includes(n)} /> {n} <span className="muted">{counts[n]}</span></label>)}
        </fieldset>
        <button type="submit">Import selected layers</button>
      </form>
    );
  };
  if (e) return <div><p className="msg"><span style={{ color: CRIT.color }} aria-hidden="true">{CRIT.icon}</span> {e.message}</p>{e.layers && picker(e.layers, [])}</div>;
  if (!r) return null;
  const outside = r.walls_outside.length + r.zones_outside.length;
  const warns = [...r.warnings, ...(outside ? [`${outside} item(s) lie outside the floor and will be refused on save.`] : [])];
  return (
    <div>
      <p>{r.walls.length} walls and {r.zones.length} zones read from {r.format.toUpperCase()}{r.metres_per_unit ? `, ${r.metres_per_unit} m per unit` : ''}.</p>
      {warns.map((w) => <p className="msg" key={w}><span style={{ color: WARN.color }} aria-hidden="true">{WARN.icon}</span> {WARN.label}: {w}</p>)}
      {r.layers && picker(r.layers, r.wall_layers ?? [])}
      <div className="row">
        {r.walls.length > 0 && <><button onClick={() => onWalls(true)}>Replace all walls</button><button onClick={() => onWalls(false)}>Add walls</button></>}
        {r.zones.length > 0 && <button onClick={onZones}>Add zones</button>}
      </div>
    </div>
  );
}

function hintText(S: St): string {
  if (S.georef.pick >= 0) return `Click the floor position of point ${S.georef.pick + 1} (snaps to wall corners). Esc cancels.`;
  switch (S.tool) {
    case 'wall': return 'Click the start, then the end of each wall; walls chain until Esc or right-click. Shift keeps it at 0° or 90°. Ends snap to corners.';
    case 'door': return 'Click a wall where the door is: a gap of the given width is cut, centred there.';
    case 'zone': return 'Click the corners; click the first corner or press Enter to close the zone. Backspace removes the last corner.';
    case 'georef': return S.planImg
      ? (S.mode === 'image' ? 'Click recognisable points on the plan (corners, columns). Drag to move one; Delete removes the selected one.' : 'Preview of the plan placed with the current fit.')
      : 'Upload a plan image first.';
    default: return 'Click a wall or zone to select it; drag ends and corners. Double-click a zone edge to add a corner. Delete removes the selection. Wheel zooms, drag pans; arrow keys and +/- too.';
  }
}

// ---------- drawing ----------
function makeView(S: St, W: number, H: number): ViewT {
  const pad = 28;
  if (S.mode === 'image' && S.planImg) {
    const img = S.planImg, cam = S.cams.image;
    const s = Math.min((W - 2 * pad) / img.width, (H - 2 * pad) / img.height) * cam.zoom;
    const ox = (W - img.width * s) / 2 + cam.x, oy = (H - img.height * s) / 2 + cam.y;
    return { s, X: (u) => ox + u * s, Y: (v) => oy + v * s, inv: (px, py) => [(px - ox) / s, (py - oy) / s] };
  }
  const g = S.geom!.grid, cam = S.cams.floor;
  const s = Math.min((W - 2 * pad) / g.width_m, (H - 2 * pad) / g.height_m) * cam.zoom;
  const ox = (W - g.width_m * s) / 2 + cam.x, oy = (H - g.height_m * s) / 2 - cam.y;
  return {
    s,
    X: (x) => ox + (x - g.origin_x) * s,
    Y: (y) => H - oy - (y - g.origin_y) * s,
    inv: (px, py) => [(px - ox) / s + g.origin_x, (H - oy - py) / s + g.origin_y],
  };
}

function handle(ctx: CanvasRenderingContext2D, x: number, y: number, on = false) {
  ctx.beginPath(); ctx.rect(x - 4, y - 4, 8, 8);
  ctx.fillStyle = on ? SEL : '#fff'; ctx.fill();
  ctx.strokeStyle = SEL; ctx.lineWidth = 1.5; ctx.stroke();
}
function marker(ctx: CanvasRenderingContext2D, x: number, y: number, n: number, on: boolean) {
  ctx.beginPath(); ctx.arc(x, y, 9, 0, 2 * Math.PI);
  ctx.fillStyle = on ? SEL : ACCENT; ctx.fill();
  ctx.strokeStyle = '#fff'; ctx.lineWidth = 2; ctx.stroke();
  ctx.fillStyle = '#fff'; ctx.font = '600 11px system-ui, sans-serif'; ctx.textAlign = 'center'; ctx.textBaseline = 'middle';
  ctx.fillText(String(n), x, y + 0.5);
}
function label(ctx: CanvasRenderingContext2D, text: string, x: number, y: number) {
  ctx.font = '12px system-ui, sans-serif'; ctx.textAlign = 'center'; ctx.textBaseline = 'middle';
  const w = ctx.measureText(text).width + 8;
  ctx.fillStyle = 'rgba(255,255,255,0.9)'; ctx.fillRect(x - w / 2, y - 9, w, 18);
  ctx.fillStyle = '#191919'; ctx.fillText(text, x, y);
}

function drawAll(c: HTMLCanvasElement, S: St) {
  if (!S.geom || !S.floor) return;
  const r = c.getBoundingClientRect();
  const dpr = window.devicePixelRatio || 1;
  c.width = Math.round(r.width * dpr);
  c.height = Math.round(r.height * dpr);
  const ctx = c.getContext('2d')!;
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  ctx.clearRect(0, 0, r.width, r.height);
  S.mode = S.tool === 'georef' && S.planImg && S.georef.pick < 0 && !S.georef.preview ? 'image' : 'floor';
  const v = S.view = makeView(S, r.width, r.height);
  if (S.mode === 'image') {
    const img = S.planImg!;
    ctx.imageSmoothingEnabled = v.s < 1;
    ctx.drawImage(img, v.X(0), v.Y(0), img.width * v.s, img.height * v.s);
    ctx.strokeStyle = '#999'; ctx.lineWidth = 1;
    ctx.strokeRect(v.X(0), v.Y(0), img.width * v.s, img.height * v.s);
    S.georef.points.forEach((p, i) => marker(ctx, v.X(p.source.x), v.Y(p.source.y), i + 1, i === S.georef.sel));
    return;
  }
  const g = S.geom, grid = g.grid, f = S.floor;
  ctx.fillStyle = '#fafafa';
  ctx.fillRect(v.X(grid.origin_x), v.Y(grid.origin_y + grid.height_m), grid.width_m * v.s, grid.height_m * v.s);
  ctx.strokeStyle = '#c8c8c8'; ctx.lineWidth = 1; ctx.setLineDash([6, 4]);
  ctx.strokeRect(v.X(grid.origin_x), v.Y(grid.origin_y + grid.height_m), grid.width_m * v.s, grid.height_m * v.s);
  ctx.setLineDash([]);

  const preview = S.tool === 'georef' && S.georef.preview && S.georef.fit;
  const t = preview ? S.georef.fit!.transform : f.plan?.transform;
  if (S.planImg && t && S.showPlan) {
    ctx.save();
    ctx.globalAlpha = preview ? 0.6 : 0.4;
    const s = v.s;
    ctx.transform(s * t[0], -s * t[3], s * t[1], -s * t[4], v.X(0) + s * t[2], v.Y(0) - s * t[5]);
    ctx.drawImage(S.planImg, 0, 0);
    ctx.restore();
  }
  if (S.showFov) {
    for (const cam of f.cameras) {
      ctx.beginPath();
      for (const poly of geomPolys(cam.fov)) for (const ring of poly) { ring.forEach(([x, y], i) => (i ? ctx.lineTo(v.X(x), v.Y(y)) : ctx.moveTo(v.X(x), v.Y(y)))); ctx.closePath(); }
      ctx.fillStyle = 'rgba(120,120,120,0.08)'; ctx.fill('evenodd');
      ctx.strokeStyle = 'rgba(90,90,90,0.6)'; ctx.lineWidth = 1; ctx.setLineDash([4, 3]); ctx.stroke(); ctx.setLineDash([]);
    }
  }
  const bad = { wall: new Set<number>(), zone: new Set<number>() };
  for (const p of S.problems) if (p.item === 'wall' || p.item === 'zone') bad[p.item].add(p.index);
  g.zones.forEach((z, i) => {
    if (z.polygon.length < 2) return;
    ctx.beginPath();
    z.polygon.forEach(([x, y], k) => (k ? ctx.lineTo(v.X(x), v.Y(y)) : ctx.moveTo(v.X(x), v.Y(y))));
    ctx.closePath();
    const on = S.sel?.type === 'zone' && S.sel.i === i;
    ctx.fillStyle = on ? 'rgba(37,125,224,0.16)' : 'rgba(37,125,224,0.07)';
    ctx.fill();
    ctx.lineWidth = on ? 2 : 1;
    ctx.strokeStyle = bad.zone.has(i) ? BAD : on ? SEL : ACCENT;
    if (bad.zone.has(i)) ctx.setLineDash([5, 3]);
    ctx.stroke();
    ctx.setLineDash([]);
  });
  ctx.lineCap = 'round';
  g.walls.forEach((w, i) => {
    const on = S.sel?.type === 'wall' && S.sel.i === i;
    ctx.beginPath(); ctx.moveTo(v.X(w[0]), v.Y(w[1])); ctx.lineTo(v.X(w[2]), v.Y(w[3]));
    ctx.strokeStyle = bad.wall.has(i) ? BAD : on ? SEL : '#2b2b2b';
    ctx.lineWidth = on ? 4 : 2.5;
    if (bad.wall.has(i)) ctx.setLineDash([6, 4]);
    ctx.stroke();
    ctx.setLineDash([]);
  });
  if (S.tool === 'wall' || S.tool === 'zone' || S.georef.pick >= 0) {
    ctx.fillStyle = '#2b2b2b';
    for (const w of g.walls) for (const e of [0, 1]) { ctx.beginPath(); ctx.arc(v.X(w[2 * e]), v.Y(w[2 * e + 1]), 2.2, 0, 2 * Math.PI); ctx.fill(); }
  }
  for (const cam of f.cameras) {
    const px = v.X(cam.position.x), py = v.Y(cam.position.y);
    if (cam.pose) {
      const a = (cam.pose.yaw_deg * Math.PI) / 180;
      ctx.strokeStyle = '#191919'; ctx.lineWidth = 2;
      ctx.beginPath(); ctx.moveTo(px, py); ctx.lineTo(px + 14 * Math.cos(a), py - 14 * Math.sin(a)); ctx.stroke();
    }
    ctx.beginPath(); ctx.arc(px, py, 5, 0, 2 * Math.PI);
    ctx.fillStyle = '#191919'; ctx.fill(); ctx.strokeStyle = '#fff'; ctx.lineWidth = 2; ctx.stroke();
  }
  ctx.font = '600 12px system-ui, sans-serif'; ctx.textAlign = 'center'; ctx.textBaseline = 'middle';
  for (const z of g.zones) {
    if (z.polygon.length < 3) continue;
    const [cx, cy] = ringCentroid(z.polygon);
    ctx.lineWidth = 3; ctx.strokeStyle = 'rgba(255,255,255,0.85)'; ctx.strokeText(z.name, v.X(cx), v.Y(cy));
    ctx.fillStyle = '#191919'; ctx.fillText(z.name, v.X(cx), v.Y(cy));
  }
  if (S.sel?.type === 'wall') {
    const w = g.walls[S.sel.i];
    if (w) { handle(ctx, v.X(w[0]), v.Y(w[1])); handle(ctx, v.X(w[2]), v.Y(w[3])); }
  } else if (S.sel?.type === 'zone') {
    const z = g.zones[S.sel.i];
    const dk = S.drag?.type === 'vert' ? S.drag.k : -1;
    if (z) z.polygon.forEach(([x, y], k) => handle(ctx, v.X(x), v.Y(y), dk === k));
  }
  if (S.tool === 'georef') {
    S.georef.points.forEach((p, i) => { if (p.floor && Number.isFinite(p.floor.x) && Number.isFinite(p.floor.y)) marker(ctx, v.X(p.floor.x), v.Y(p.floor.y), i + 1, i === S.georef.sel || i === S.georef.pick); });
  }
  drawDraft(ctx, v, S);
}

function drawDraft(ctx: CanvasRenderingContext2D, v: ViewT, S: St) {
  if (!S.cursor || S.drag) return;
  const [px, py] = S.cursor;
  const g = S.geom!;
  if (S.tool === 'door') {
    let best = -1, bd = HIT, bt = 0;
    g.walls.forEach((w, i) => { const { d, t } = distSeg(px, py, v.X(w[0]), v.Y(w[1]), v.X(w[2]), v.Y(w[3])); if (d < bd) { bd = d; best = i; bt = t; } });
    if (best >= 0 && S.doorW > 0) {
      const w = g.walls[best], L = Math.hypot(w[2] - w[0], w[3] - w[1]);
      const at = (d: number) => [w[0] + ((w[2] - w[0]) * d) / L, w[1] + ((w[3] - w[1]) * d) / L];
      const a = at(Math.max(0, bt * L - S.doorW / 2)), b = at(Math.min(L, bt * L + S.doorW / 2));
      ctx.strokeStyle = '#fff'; ctx.lineWidth = 5;
      ctx.beginPath(); ctx.moveTo(v.X(a[0]), v.Y(a[1])); ctx.lineTo(v.X(b[0]), v.Y(b[1])); ctx.stroke();
      ctx.strokeStyle = SEL; ctx.lineWidth = 1.5; ctx.setLineDash([3, 3]); ctx.stroke(); ctx.setLineDash([]);
    }
    return;
  }
  if (S.tool !== 'wall' && S.tool !== 'zone' && S.georef.pick < 0) return;
  const anchor: XY | null = S.tool === 'wall' && S.draft && 'a' in S.draft ? S.draft.a
    : S.tool === 'zone' && S.draft && 'pts' in S.draft ? S.draft.pts[S.draft.pts.length - 1] ?? null : null;
  const { p, snapped } = snapPoint(v.inv(px, py), [px, py], snapTargets(g.walls, g.zones), (x, y) => [v.X(x), v.Y(y)], SNAP, anchor, S.shift);
  if (snapped) {
    ctx.beginPath(); ctx.arc(v.X(p[0]), v.Y(p[1]), 6, 0, 2 * Math.PI);
    ctx.strokeStyle = ACCENT; ctx.lineWidth = 2; ctx.stroke();
  }
  ctx.strokeStyle = ACCENT; ctx.lineWidth = 2; ctx.setLineDash([5, 4]);
  if (S.tool === 'wall' && S.draft && 'a' in S.draft) {
    const a = S.draft.a;
    ctx.beginPath(); ctx.moveTo(v.X(a[0]), v.Y(a[1])); ctx.lineTo(v.X(p[0]), v.Y(p[1])); ctx.stroke();
    ctx.setLineDash([]);
    label(ctx, `${fmt(Math.hypot(p[0] - a[0], p[1] - a[1]), 2)} m`, (v.X(a[0]) + v.X(p[0])) / 2, (v.Y(a[1]) + v.Y(p[1])) / 2 - 10);
  } else if (S.tool === 'zone' && S.draft && 'pts' in S.draft && S.draft.pts.length) {
    const pts = S.draft.pts;
    ctx.beginPath();
    pts.forEach(([x, y], k) => (k ? ctx.lineTo(v.X(x), v.Y(y)) : ctx.moveTo(v.X(x), v.Y(y))));
    ctx.lineTo(v.X(p[0]), v.Y(p[1]));
    ctx.stroke();
    ctx.setLineDash([]);
    pts.forEach(([x, y]) => handle(ctx, v.X(x), v.Y(y), false));
  }
  ctx.setLineDash([]);
}
