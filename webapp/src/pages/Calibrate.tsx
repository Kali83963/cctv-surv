// Calibration studio (REQ-018-5, replaces calibrate.html; SPEC-012). Point pairs: click the
// snapshot and the floor plan (either order) to add a pair, drag a marker to move it, select a
// row or marker and press Delete to remove it. With 4+ pairs the server fits as a dry run.
// ROI: click the snapshot to add vertices. Save stores both and shows coverage before → after.
// The panes are canvases: image pixels and floor metres, not map coordinates.
import { useCallback, useEffect, useReducer, useRef } from 'react';
import { Link, useNavigate, useParams } from 'react-router';
import { useQueryClient } from '@tanstack/react-query';
import { api, enc } from '../api/client';
import type { CalibrationResult, Camera, Correspondence, Coverage, Floor, Point } from '../api/types';
import { apply, invert, outliers, project } from '../lib/homography';
import { geomLines, geomPolys } from '../lib/geometry';
import { fmt } from '../lib/format';
import { ACCENT, ACCENT_DARK, fitGrade } from '../lib/palette';

const HIT = 9;

interface View {
  X: (x: number) => number; Y: (y: number) => number;
  inv: (px: number, py: number) => Point;
  inside: (p: Point) => boolean; clamp: (p: Point) => Point;
}

interface State {
  cam: Camera | null; floor: Floor | null; coverage: Coverage | null; covBefore: number | null;
  img: ImageBitmap | null; snapMeta: { source: string | null; at: string | null; synthetic: boolean } | null;
  pairs: Correspondence[]; pending: { side: 'image' | 'world'; p: Point } | null; sel: number; roi: Point[];
  pairsDirty: boolean; roiDirty: boolean; tool: 'points' | 'roi';
  fit: CalibrationResult | null; fitErr: string; fitSeq: number; fitTimer: number;
  views: { img?: View; plan?: View }; drag: { id: 'img' | 'plan'; kind: 'pair' | 'roi'; i: number } | null;
  status: string; saveMsg: string; saving: boolean;
}

const round = (p: Point, d: number): Point => { const k = 10 ** d; return { x: Math.round(p.x * k) / k, y: Math.round(p.y * k) / k }; };

export default function Calibrate() {
  const { cameraId } = useParams();
  const nav = useNavigate();
  const qc = useQueryClient();
  const [, rerender] = useReducer((n: number) => n + 1, 0);
  const S = useRef<State>({
    cam: null, floor: null, coverage: null, covBefore: null, img: null, snapMeta: null,
    pairs: [], pending: null, sel: -1, roi: [], pairsDirty: false, roiDirty: false, tool: 'points',
    fit: null, fitErr: '', fitSeq: 0, fitTimer: 0, views: {}, drag: null, status: '', saveMsg: '', saving: false,
  }).current;
  const imgRef = useRef<HTMLCanvasElement>(null);
  const planRef = useRef<HTMLCanvasElement>(null);

  const draw = useCallback(() => {
    if (!S.cam || !S.floor) return;
    if (imgRef.current) drawImage(imgRef.current, S);
    if (planRef.current) drawPlan(planRef.current, S);
  }, [S]);
  const update = useCallback(() => { rerender(); draw(); }, [draw]);

  const fit = useCallback(async () => {
    const seq = ++S.fitSeq;
    if (!S.cam || S.pairs.length < 4) { S.fit = null; S.fitErr = ''; update(); return; }
    try {
      const res = await api.send<CalibrationResult>('POST', `/v1/cameras/${enc(S.cam.id)}/calibration?dry_run=true`, { points: S.pairs });
      if (seq !== S.fitSeq) return;
      S.fit = res; S.fitErr = '';
    } catch (e) {
      if (seq !== S.fitSeq) return;
      S.fit = null; S.fitErr = (e as Error).message;
    }
    update();
  }, [S, update]);
  const scheduleFit = useCallback((delay = 250) => { clearTimeout(S.fitTimer); S.fitTimer = window.setTimeout(() => void fit(), delay); }, [S, fit]);

  const loadSnapshot = useCallback(async () => {
    if (!S.cam) return;
    S.status = 'Loading snapshot…'; update();
    try {
      const r = await api.req(`/v1/cameras/${enc(S.cam.id)}/snapshot`, { cache: 'no-store' });
      S.img = await createImageBitmap(await r.blob());
      S.snapMeta = { source: r.headers.get('X-Source-Size'), at: r.headers.get('X-Captured-At'), synthetic: r.headers.get('X-Synthetic') === 'true' };
      S.status = '';
    } catch (e) {
      S.img = null;
      S.status = `Snapshot unavailable: ${(e as Error).message}. Points can still be placed on a blank ${S.cam.image_w}×${S.cam.image_h} frame.`;
    }
    update();
  }, [S, update]);

  // load
  useEffect(() => {
    let alive = true;
    (async () => {
      try {
        const cam = await api.get<Camera>(`/v1/cameras/${enc(cameraId!)}`);
        const [floor, coverage] = await Promise.all([
          api.get<Floor>(`/v1/floors/${enc(cam.floor_id)}`), api.get<Coverage>(`/v1/floors/${enc(cam.floor_id)}/coverage`),
        ]);
        if (!alive) return;
        Object.assign(S, {
          cam, floor, coverage, covBefore: null, pairsDirty: false, roiDirty: false, pending: null, sel: -1, fit: null, fitErr: '', saveMsg: '',
          pairs: (cam.calibration_points ?? []).map((p) => ({ image: { ...p.image }, world: { ...p.world } })),
          roi: (cam.roi ?? []).map((p) => ({ ...p })),
        });
        update();
        scheduleFit(0);
        await loadSnapshot();
      } catch (e) { S.status = `Could not load camera: ${(e as Error).message}`; update(); }
    })();
    return () => { alive = false; };
  }, [cameraId]); // eslint-disable-line react-hooks/exhaustive-deps

  // redraw on resize, keys, leave guard
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const t = e.target as HTMLElement;
      if (t.tagName === 'INPUT' || t.tagName === 'SELECT' || t.tagName === 'TEXTAREA') return;
      if (e.key === 'Escape') { S.pending = null; update(); }
      if (e.key === 'Delete' || e.key === 'Backspace') {
        if (S.tool === 'roi' && S.roi.length) { S.roi.pop(); S.roiDirty = true; update(); e.preventDefault(); } else if (S.tool === 'points' && S.sel >= 0) { removePair(S.sel); e.preventDefault(); }
      }
    };
    const onLeave = (e: BeforeUnloadEvent) => { if (S.pairsDirty || S.roiDirty) e.preventDefault(); };
    const ro = new ResizeObserver(() => draw());
    if (imgRef.current) ro.observe(imgRef.current);
    if (planRef.current) ro.observe(planRef.current);
    window.addEventListener('keydown', onKey);
    window.addEventListener('beforeunload', onLeave);
    return () => { window.removeEventListener('keydown', onKey); window.removeEventListener('beforeunload', onLeave); ro.disconnect(); clearTimeout(S.fitTimer); };
  }, []); // eslint-disable-line react-hooks/exhaustive-deps

  function removePair(i: number) {
    S.pairs.splice(i, 1); S.sel = -1; S.pairsDirty = true; scheduleFit(0); update();
  }

  function hit(id: 'img' | 'plan', px: number, py: number): { kind: 'pair' | 'roi'; i: number } | null {
    const v = S.views[id];
    if (!v) return null;
    const near = (x: number, y: number) => Math.hypot(x - px, y - py) <= HIT;
    if (id === 'img' && S.tool === 'roi') {
      for (let i = S.roi.length - 1; i >= 0; i--) if (near(v.X(S.roi[i].x), v.Y(S.roi[i].y))) return { kind: 'roi', i };
      return null;
    }
    if (S.tool !== 'points') return null;
    for (let i = S.pairs.length - 1; i >= 0; i--) {
      const p = id === 'img' ? S.pairs[i].image : S.pairs[i].world;
      if (near(v.X(p.x), v.Y(p.y))) return { kind: 'pair', i };
    }
    return null;
  }

  const pos = (e: React.PointerEvent) => { const r = (e.target as HTMLElement).getBoundingClientRect(); return [e.clientX - r.left, e.clientY - r.top] as const; };

  function onDown(id: 'img' | 'plan', e: React.PointerEvent) {
    const v = S.views[id];
    if (!v) return;
    const [px, py] = pos(e);
    const h = hit(id, px, py);
    if (h) {
      S.drag = { id, ...h };
      if (h.kind === 'pair') S.sel = h.i;
      (e.target as HTMLElement).setPointerCapture(e.pointerId);
      update();
      return;
    }
    const p = v.inv(px, py);
    if (!v.inside(p)) return;
    if (S.tool === 'roi') {
      if (id !== 'img') return;
      S.roi.push(round(p, 0)); S.roiDirty = true; update();
      return;
    }
    const side = id === 'img' ? 'image' : 'world';
    const q = round(p, side === 'image' ? 0 : 2);
    if (S.pending && S.pending.side !== side) {
      S.pairs.push(side === 'image' ? { image: q, world: S.pending.p } : { image: S.pending.p, world: q });
      S.sel = S.pairs.length - 1; S.pending = null; S.pairsDirty = true;
      scheduleFit();
    } else S.pending = { side, p: q };
    update();
  }

  function onMove(id: 'img' | 'plan', e: React.PointerEvent) {
    if (!S.drag || S.drag.id !== id) return;
    const v = S.views[id]!;
    const [px, py] = pos(e);
    const p = v.clamp(v.inv(px, py));
    if (S.drag.kind === 'roi') { S.roi[S.drag.i] = round(p, 0); S.roiDirty = true; } else {
      const side = id === 'img' ? 'image' : 'world';
      S.pairs[S.drag.i][side] = round(p, side === 'image' ? 0 : 2);
      S.pairsDirty = true;
      scheduleFit(120);
    }
    update();
  }

  function onUp() {
    if (S.drag?.kind === 'pair') scheduleFit(0);
    S.drag = null;
  }

  async function save() {
    if (!S.cam || !S.coverage) return;
    S.saving = true; update();
    const before = S.coverage.coverage_pct;
    try {
      const id = enc(S.cam.id);
      if (S.pairsDirty && S.pairs.length >= 4) { await api.send('POST', `/v1/cameras/${id}/calibration`, { points: S.pairs }); S.pairsDirty = false; }
      if (S.roiDirty) {
        if (S.roi.length > 0 && S.roi.length < 3) throw new Error('an ROI needs at least 3 vertices');
        await api.send('PUT', `/v1/cameras/${id}/roi`, { polygon: S.roi });
        S.roiDirty = false;
      }
      const [cam, cov] = await Promise.all([api.get<Camera>(`/v1/cameras/${id}`), api.get<Coverage>(`/v1/floors/${enc(S.cam.floor_id)}/coverage`)]);
      S.cam = cam; S.coverage = cov; S.covBefore = before;
      S.floor!.cameras = S.floor!.cameras.map((c) => (c.id === cam.id ? cam : c));
      S.saveMsg = 'Saved. The vision-worker applies it within 15 s.';
      void qc.invalidateQueries();
      scheduleFit(0);
    } catch (e) { S.saveMsg = `Not saved: ${(e as Error).message}`; }
    S.saving = false;
    update();
  }

  const setTool = (t: 'points' | 'roi') => { S.tool = t; S.pending = null; update(); };
  const n = S.pairs.length;
  const out = outliers(S.fit);
  const dirty = S.pairsDirty || S.roiDirty;
  const m = S.snapMeta, cam = S.cam;
  let meta = cam ? `${cam.image_w}×${cam.image_h} px` : '';
  if (m && cam) {
    meta += m.synthetic ? ' · synthetic (simulated camera)' : m.at ? ` · captured ${new Date(m.at).toLocaleTimeString()}` : '';
    const [sw, sh] = (m.source ?? '').split('x').map(Number);
    if (sw && sh && Math.abs(sw / sh - cam.image_w / cam.image_h) > 0.02 * (cam.image_w / cam.image_h)) {
      meta += ` · ▲ stream is ${sw}×${sh}: the snapshot is stretched; register the camera with the stream's aspect ratio`;
    }
  }
  const grade = S.fit ? fitGrade(S.fit.rms_error_m) : null;

  return (
    <div className="shell" style={{ minHeight: 0 }}>
      <div className="toolbar" style={{ padding: '8px 12px 0' }}>
        <Link to={cam ? `/cameras/${enc(cam.id)}` : '/cameras'}>← Camera</Link>
        <strong>Calibration studio</strong>
        {S.floor && (
          <label>Camera{' '}
            <select value={cam?.id ?? ''} onChange={(e) => { if (dirty && !confirm('Discard unsaved changes?')) return; nav(`/calibrate/${enc(e.target.value)}`); }}>
              {S.floor.cameras.map((c) => <option key={c.id} value={c.id}>{c.name || c.id}</option>)}
            </select>
          </label>
        )}
        <div className="seg" role="tablist" aria-label="Tool">
          <button role="tab" aria-selected={S.tool === 'points'} className={S.tool === 'points' ? 'on' : ''} onClick={() => setTool('points')}>Point pairs</button>
          <button role="tab" aria-selected={S.tool === 'roi'} className={S.tool === 'roi' ? 'on' : ''} onClick={() => setTool('roi')}>Region of interest</button>
        </div>
        <button onClick={() => void loadSnapshot()}>Refresh snapshot</button>
        <span className="muted" role="status">{S.status}</span>
      </div>
      <div className="studio">
        <section className="pane">
          <h2>Camera snapshot <span className="muted">{meta}</span></h2>
          <div className="canvaswrap">
            <canvas ref={imgRef} tabIndex={0} aria-label="Camera snapshot: click to place image points or ROI vertices; drag to move them"
              onPointerDown={(e) => onDown('img', e)} onPointerMove={(e) => onMove('img', e)} onPointerUp={onUp} onPointerCancel={onUp} />
          </div>
          <p className="muted hint">
            {S.tool === 'roi'
              ? 'Click to add ROI vertices around the floor area to analyse; drag a vertex to move it; Delete removes the last one.'
              : S.pending
                ? `Now click the matching point on the ${S.pending.side === 'image' ? 'floor plan' : 'snapshot'} (Esc cancels).`
                : 'Click a floor feature on the snapshot, then the same feature on the floor plan (tile corners, door edges, markers). Spread points across the floor.'}
          </p>
        </section>
        <section className="pane">
          <h2>Floor plan <span className="muted">{S.floor?.name}</span></h2>
          <div className="canvaswrap">
            <canvas ref={planRef} tabIndex={0} aria-label="Floor plan: click to place floor points; drag to move them"
              onPointerDown={(e) => onDown('plan', e)} onPointerMove={(e) => onMove('plan', e)} onPointerUp={onUp} onPointerCancel={onUp} />
          </div>
          <p className="muted hint">Floor coordinates are metres. Dashed outline: field of view from the fit; grey: the stored one. Red lines: residuals.</p>
        </section>
        <aside className="panel">
          <section className="card">
            <h2>Fit quality</h2>
            <div className="quality">
              {S.fitErr || !S.fit || !grade ? '–' : <><span style={{ color: grade.color }} aria-hidden="true">{grade.icon}</span> {grade.label} <b>±{fmt(S.fit.rms_error_m, 2)} m</b> RMS</>}
            </div>
            <div className="muted">
              {S.fitErr ? `Cannot fit: ${S.fitErr}` : !S.fit ? `Add at least 4 point pairs (${n} so far).` : (
                <>
                  {n} pairs. Good &lt; 0.3 m, acceptable &lt; 0.5 m.
                  {[...out].map((i) => <span key={i}> ▲ Pair {i + 1} looks wrong: without it the others fit to ±{fmt(S.fit!.without_rms_m![i], 2)} m. Check or delete it.</span>)}
                  {n < 6 && ' More pairs, spread out, make the fit robust.'}
                </>
              )}
            </div>
          </section>
          <section className="card">
            <h2>Point pairs</h2>
            <div className="tablewrap pairs">
              <table>
                <thead><tr><th>#</th><th>Image (px)</th><th>Floor (m)</th><th>Error</th><th /></tr></thead>
                <tbody>
                  {S.pairs.map((p, i) => {
                    const err = S.fit?.errors_m?.[i];
                    return (
                      <tr key={i} data-i={i} className={i === S.sel ? 'sel' : ''} onClick={() => { S.sel = i; update(); }}>
                        <td>{i + 1}</td><td>{fmt(p.image.x, 0)}, {fmt(p.image.y, 0)}</td><td>{fmt(p.world.x, 2)}, {fmt(p.world.y, 2)}</td>
                        <td>{err == null ? '–' : `${fmt(err, 2)} m`}{out.has(i) && <span className="flag" title={`Without this pair the others fit to ±${fmt(S.fit!.without_rms_m![i], 2)} m`}> ▲</span>}</td>
                        <td><button className="link" aria-label={`Delete pair ${i + 1}`} onClick={(e) => { e.stopPropagation(); removePair(i); }}>✕</button></td>
                      </tr>
                    );
                  })}
                  {!n && <tr><td colSpan={5} className="muted">No pairs yet.</td></tr>}
                </tbody>
              </table>
            </div>
            <div className="muted">{S.pending ? `Pair ${n + 1}: ${S.pending.side === 'image' ? 'image' : 'floor'} point placed.` : ''}</div>
          </section>
          <section className="card">
            <h2>Region of interest</h2>
            <div className="muted">
              {S.roi.length === 0 ? 'Whole image.' : S.roi.length < 3 ? `${S.roi.length} vert${S.roi.length > 1 ? 'ices' : 'ex'}: add at least 3.`
                : `${S.roi.length} vertices. Detections with feet outside are ignored, and the field of view shrinks to match.`}
            </div>
            <div className="row">
              <button onClick={() => { S.roi.pop(); S.roiDirty = true; update(); }}>Remove last vertex</button>
              <button onClick={() => { S.roi = []; S.roiDirty = true; update(); }}>Whole image</button>
            </div>
          </section>
          <section className="card">
            <h2>Coverage</h2>
            <div className="kv"><span>Walkable area covered</span><b>{S.covBefore != null ? `${fmt(S.covBefore, 1)}% → ` : ''}{fmt(S.coverage?.coverage_pct, 1)}%</b></div>
            <button className="primary" style={{ marginTop: 10 }} disabled={S.saving || !((S.pairsDirty && n >= 4 && S.fit) || S.roiDirty)} onClick={() => void save()}>Save</button>
            <div className="muted">{S.saveMsg}</div>
          </section>
        </aside>
      </div>
    </div>
  );
}

function setupCanvas(c: HTMLCanvasElement) {
  const r = c.getBoundingClientRect();
  const dpr = window.devicePixelRatio || 1;
  c.width = Math.round(r.width * dpr);
  c.height = Math.round(r.height * dpr);
  const ctx = c.getContext('2d')!;
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  ctx.clearRect(0, 0, r.width, r.height);
  return { ctx, W: r.width, H: r.height };
}

function marker(ctx: CanvasRenderingContext2D, x: number, y: number, n: number, selected: boolean, pending: boolean) {
  ctx.beginPath();
  ctx.arc(x, y, 7, 0, 2 * Math.PI);
  ctx.fillStyle = selected ? ACCENT_DARK : ACCENT;
  ctx.fill();
  ctx.lineWidth = 2;
  ctx.strokeStyle = '#fff';
  if (pending) ctx.setLineDash([3, 2]);
  ctx.stroke();
  ctx.setLineDash([]);
  ctx.fillStyle = '#fff';
  ctx.font = '600 10px system-ui, sans-serif';
  ctx.textAlign = 'center';
  ctx.textBaseline = 'middle';
  ctx.fillText(String(n), x, y + 0.5);
}

function tracePolys(ctx: CanvasRenderingContext2D, g: Parameters<typeof geomPolys>[0], v: View) {
  ctx.beginPath();
  for (const poly of geomPolys(g)) for (const ring of poly) {
    ring.forEach(([x, y], i) => (i ? ctx.lineTo(v.X(x), v.Y(y)) : ctx.moveTo(v.X(x), v.Y(y))));
    ctx.closePath();
  }
}

function drawImage(c: HTMLCanvasElement, S: State) {
  const { ctx, W, H } = setupCanvas(c);
  const cam = S.cam!, f = S.floor!;
  const iw = cam.image_w, ih = cam.image_h, pad = 8;
  const s = Math.min((W - 2 * pad) / iw, (H - 2 * pad) / ih);
  const ox = (W - iw * s) / 2, oy = (H - ih * s) / 2;
  const v: View = {
    X: (u) => ox + u * s, Y: (y) => oy + y * s,
    inv: (px, py) => ({ x: (px - ox) / s, y: (py - oy) / s }),
    inside: (p) => p.x >= 0 && p.y >= 0 && p.x <= iw && p.y <= ih,
    clamp: (p) => ({ x: Math.max(0, Math.min(iw, p.x)), y: Math.max(0, Math.min(ih, p.y)) }),
  };
  S.views.img = v;
  if (S.img) ctx.drawImage(S.img, ox, oy, iw * s, ih * s);
  else { ctx.fillStyle = '#3a3a3a'; ctx.fillRect(ox, oy, iw * s, ih * s); }

  // Reprojected 1 m floor grid through the fitted homography (REQ-012-2).
  const h = S.fit?.homography;
  const inv = h && invert(h);
  if (inv && S.pairs.length) {
    const ref = S.pairs[0].world;
    const sign = Math.sign(apply(inv, ref.x, ref.y)[2]) || 1;
    const x0 = Math.ceil(f.origin_x), x1 = Math.floor(f.origin_x + f.width_m);
    const y0 = Math.ceil(f.origin_y), y1 = Math.floor(f.origin_y + f.height_m);
    ctx.save();
    ctx.beginPath(); ctx.rect(ox, oy, iw * s, ih * s); ctx.clip();
    ctx.strokeStyle = 'rgba(255, 214, 0, 0.75)';
    ctx.lineWidth = 1;
    const seg = (ax: number, ay: number, bx: number, by: number) => {
      ctx.beginPath();
      let pen = false;
      for (let k = 0; k <= 60; k++) {
        const t = k / 60;
        const [u, w2, w] = apply(inv, ax + (bx - ax) * t, ay + (by - ay) * t);
        if (w * sign <= 1e-9) { pen = false; continue; }
        const px = v.X(u / w), py = v.Y(w2 / w);
        if (Math.abs(px) > 1e5 || Math.abs(py) > 1e5) { pen = false; continue; }
        if (pen) ctx.lineTo(px, py); else ctx.moveTo(px, py);
        pen = true;
      }
      ctx.stroke();
    };
    for (let x = x0; x <= x1; x++) seg(x, f.origin_y, x, f.origin_y + f.height_m);
    for (let y = y0; y <= y1; y++) seg(f.origin_x, y, f.origin_x + f.width_m, y);
    ctx.restore();
  }

  if (S.roi.length >= 3) {
    ctx.beginPath();
    ctx.rect(ox, oy, iw * s, ih * s);
    S.roi.forEach((p, i) => (i ? ctx.lineTo(v.X(p.x), v.Y(p.y)) : ctx.moveTo(v.X(p.x), v.Y(p.y))));
    ctx.closePath();
    ctx.fillStyle = 'rgba(0,0,0,0.45)';
    ctx.fill('evenodd');
  }
  if (S.roi.length) {
    ctx.beginPath();
    S.roi.forEach((p, i) => (i ? ctx.lineTo(v.X(p.x), v.Y(p.y)) : ctx.moveTo(v.X(p.x), v.Y(p.y))));
    if (S.roi.length >= 3) ctx.closePath();
    ctx.strokeStyle = '#fff'; ctx.lineWidth = 2; ctx.stroke();
    if (S.tool === 'roi') {
      for (const p of S.roi) {
        ctx.fillStyle = '#fff'; ctx.fillRect(v.X(p.x) - 4, v.Y(p.y) - 4, 8, 8);
        ctx.strokeStyle = ACCENT_DARK; ctx.lineWidth = 1.5; ctx.strokeRect(v.X(p.x) - 4, v.Y(p.y) - 4, 8, 8);
      }
    }
  }
  if (S.tool !== 'points') return;
  S.pairs.forEach((p, i) => marker(ctx, v.X(p.image.x), v.Y(p.image.y), i + 1, i === S.sel, false));
  if (S.pending?.side === 'image') marker(ctx, v.X(S.pending.p.x), v.Y(S.pending.p.y), S.pairs.length + 1, true, true);
}

function drawPlan(c: HTMLCanvasElement, S: State) {
  const f = S.floor!, cam = S.cam!;
  const { ctx, W, H } = setupCanvas(c);
  const pad = 16;
  const s = Math.min((W - 2 * pad) / f.width_m, (H - 2 * pad) / f.height_m);
  const ox = (W - f.width_m * s) / 2, oy = (H - f.height_m * s) / 2;
  const v: View = {
    X: (x) => ox + (x - f.origin_x) * s,
    Y: (y) => H - oy - (y - f.origin_y) * s,
    inv: (px, py) => ({ x: (px - ox) / s + f.origin_x, y: (H - oy - py) / s + f.origin_y }),
    inside: (p) => p.x >= f.origin_x && p.y >= f.origin_y && p.x <= f.origin_x + f.width_m && p.y <= f.origin_y + f.height_m,
    clamp: (p) => ({ x: Math.max(f.origin_x, Math.min(f.origin_x + f.width_m, p.x)), y: Math.max(f.origin_y, Math.min(f.origin_y + f.height_m, p.y)) }),
  };
  S.views.plan = v;
  tracePolys(ctx, f.walkable, v);
  ctx.fillStyle = '#f4f4f4';
  ctx.fill('evenodd');
  ctx.strokeStyle = '#ececec';
  ctx.lineWidth = 1;
  ctx.beginPath();
  for (let x = Math.ceil(f.origin_x); x <= f.origin_x + f.width_m; x++) { ctx.moveTo(v.X(x), v.Y(f.origin_y)); ctx.lineTo(v.X(x), v.Y(f.origin_y + f.height_m)); }
  for (let y = Math.ceil(f.origin_y); y <= f.origin_y + f.height_m; y++) { ctx.moveTo(v.X(f.origin_x), v.Y(y)); ctx.lineTo(v.X(f.origin_x + f.width_m), v.Y(y)); }
  ctx.stroke();
  ctx.strokeStyle = '#b5b5b5';
  for (const z of f.zones) { tracePolys(ctx, z.geometry, v); ctx.stroke(); }
  ctx.strokeStyle = '#2b2b2b'; ctx.lineWidth = 2; ctx.lineCap = 'round';
  ctx.beginPath();
  for (const line of geomLines(f.walls)) line.forEach(([x, y], i) => (i ? ctx.lineTo(v.X(x), v.Y(y)) : ctx.moveTo(v.X(x), v.Y(y))));
  ctx.stroke();
  ctx.fillStyle = 'rgba(120,120,120,0.10)';
  tracePolys(ctx, cam.fov, v); ctx.fill('evenodd');
  if (S.fit?.fov) {
    ctx.strokeStyle = ACCENT; ctx.lineWidth = 1.5; ctx.setLineDash([5, 3]);
    tracePolys(ctx, S.fit.fov, v); ctx.stroke();
    ctx.setLineDash([]);
  }
  const cx = v.X(cam.position.x), cy = v.Y(cam.position.y);
  ctx.beginPath(); ctx.arc(cx, cy, 5, 0, 2 * Math.PI);
  ctx.fillStyle = '#191919'; ctx.fill(); ctx.strokeStyle = '#fff'; ctx.lineWidth = 2; ctx.stroke();
  if (S.tool !== 'points') return;
  if (S.fit?.homography) {
    ctx.strokeStyle = '#dc3c3d'; ctx.lineWidth = 1.5;
    for (const p of S.pairs) {
      const q = project(S.fit.homography, p.image.x, p.image.y);
      if (!q) continue;
      ctx.beginPath(); ctx.moveTo(v.X(p.world.x), v.Y(p.world.y)); ctx.lineTo(v.X(q.x), v.Y(q.y)); ctx.stroke();
    }
  }
  S.pairs.forEach((p, i) => marker(ctx, v.X(p.world.x), v.Y(p.world.y), i + 1, i === S.sel, false));
  if (S.pending?.side === 'world') marker(ctx, v.X(S.pending.p.x), v.Y(S.pending.p.y), S.pairs.length + 1, true, true);
}
