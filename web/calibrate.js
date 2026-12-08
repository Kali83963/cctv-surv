// Calibration studio (SPEC-012). Vanilla JS + canvas, no build step (ADR-005).
// Point pairs: click the snapshot and the floor plan (either order) to add a pair, drag a
// marker to move it, select a row or marker and press Delete to remove it. With 4+ pairs the
// fit is computed by the server as a dry run (REQ-012-2). ROI: click the snapshot to add
// vertices (REQ-012-3). Save stores both and shows coverage before and after (REQ-012-4).
'use strict';

const $ = (id) => document.getElementById(id);
const ACCENT = '#257de0';
const ACCENT_DARK = '#0e3d7e';
// Reserved status palette, always with icon + label (never colour alone).
const QUALITY = [
  { max: 0.3, color: '#0aac23', icon: '●', label: 'Good' },
  { max: 0.5, color: '#fbb315', icon: '▲', label: 'Acceptable' },
  { max: Infinity, color: '#dc3c3d', icon: '■', label: 'Poor' },
];
const HIT = 9; // px

const S = {
  cam: null, floor: null, img: null, snapMeta: null,
  pairs: [], pending: null, sel: -1, roi: [],
  pairsDirty: false, roiDirty: false,
  tool: 'points', fit: null, fitErr: '', fitSeq: 0, fitTimer: null,
  views: {}, drag: null, coverage: null,
};

async function api(path, opts) {
  const r = await CV.fetch(path, opts); // signs in again on 401 (REQ-013-9)
  if (!r.ok) {
    const body = await r.json().catch(() => ({}));
    throw new Error(body.error || `${r.status} ${r.statusText}`);
  }
  return r;
}
const json = async (path, opts) => (await api(path, opts)).json();
const status = (msg) => { $('status').textContent = msg || ''; };
const fmt = (v, d = 2) => (v == null || isNaN(v) ? '–' : Number(v).toFixed(d));
const esc = (s) => String(s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));

// ---------- homography helpers (row-major 3×3, image → floor) ----------
function apply(h, x, y) {
  return [h[0] * x + h[1] * y + h[2], h[3] * x + h[4] * y + h[5], h[6] * x + h[7] * y + h[8]];
}
function project(h, x, y) {
  const [X, Y, W] = apply(h, x, y);
  return Math.abs(W) < 1e-12 ? null : { x: X / W, y: Y / W };
}
function invert(h) {
  const [a, b, c, d, e, f, g, hh, i] = h;
  const A = e * i - f * hh, B = -(d * i - f * g), C = d * hh - e * g;
  const det = a * A + b * B + c * C;
  if (Math.abs(det) < 1e-18) return null;
  const D = -(b * i - c * hh), E = a * i - c * g, F = -(a * hh - b * g);
  const G = b * f - c * e, H = -(a * f - c * d), I = a * e - b * d;
  return [A, D, G, B, E, H, C, F, I].map((v) => v / det);
}

// ---------- bootstrap ----------
async function init() {
  wire();
  try { await CV.whoami($('user')); } catch (e) { status(e.message); return; }
  if (!CV.can('config:write')) { // REQ-013-9
    status('The calibration studio needs the admin role.');
    $('save').hidden = true;
    return;
  }
  const id = new URLSearchParams(location.search).get('camera');
  if (!id) { status('No camera given: open the studio from the camera list on the map.'); return; }
  try {
    S.cam = await json(`/v1/cameras/${encodeURIComponent(id)}`);
    [S.floor, S.coverage] = await Promise.all([
      json(`/v1/floors/${encodeURIComponent(S.cam.floor_id)}`),
      json(`/v1/floors/${encodeURIComponent(S.cam.floor_id)}/coverage`),
    ]);
  } catch (e) { status(`Could not load camera: ${e.message}`); return; }
  const sel = $('camera');
  for (const c of S.floor.cameras) sel.add(new Option(c.name || c.id, c.id, false, c.id === S.cam.id));
  $('floor-name').textContent = S.floor.name;
  $('cov').textContent = `${fmt(S.coverage.coverage_pct, 1)}%`;
  S.pairs = (S.cam.calibration_points || []).map((p) => ({ image: { ...p.image }, world: { ...p.world } }));
  S.roi = (S.cam.roi || []).map((p) => ({ ...p }));
  renderAll();
  scheduleFit(0);
  await loadSnapshot();
}

async function loadSnapshot() {
  status('Loading snapshot…');
  try {
    const r = await api(`/v1/cameras/${encodeURIComponent(S.cam.id)}/snapshot`, { cache: 'no-store' });
    S.img = await createImageBitmap(await r.blob());
    S.snapMeta = {
      source: r.headers.get('X-Source-Size'), at: r.headers.get('X-Captured-At'),
      synthetic: r.headers.get('X-Synthetic') === 'true',
    };
    status('');
  } catch (e) {
    S.img = null;
    status(`Snapshot unavailable: ${e.message}. Points can still be placed on a blank ${S.cam.image_w}×${S.cam.image_h} frame.`);
  }
  renderMeta();
  draw();
}

function renderMeta() {
  const m = S.snapMeta;
  let txt = `${S.cam.image_w}×${S.cam.image_h} px`;
  if (m) {
    txt += m.synthetic ? ' · synthetic (simulated camera)' : ` · captured ${new Date(m.at).toLocaleTimeString()}`;
    const [sw, sh] = (m.source || '').split('x').map(Number);
    if (sw && sh && Math.abs(sw / sh - S.cam.image_w / S.cam.image_h) > 0.02 * (S.cam.image_w / S.cam.image_h)) {
      txt += ` · ⚠ stream is ${sw}×${sh}: the snapshot is stretched; register the camera with the stream's aspect ratio`;
    }
  }
  $('snap-meta').textContent = txt;
}

// ---------- interaction ----------
function wire() {
  $('camera').addEventListener('change', (e) => {
    if (dirty() && !confirm('Discard unsaved changes?')) { e.target.value = S.cam.id; return; }
    S.pairsDirty = S.roiDirty = false;
    location.search = `?camera=${encodeURIComponent(e.target.value)}`;
  });
  $('tool-points').addEventListener('click', () => setTool('points'));
  $('tool-roi').addEventListener('click', () => setTool('roi'));
  $('refresh-snap').addEventListener('click', loadSnapshot);
  $('roi-undo').addEventListener('click', () => { S.roi.pop(); S.roiDirty = true; renderAll(); });
  $('roi-clear').addEventListener('click', () => { S.roi = []; S.roiDirty = true; renderAll(); });
  $('save').addEventListener('click', save);
  for (const id of ['img', 'plan']) {
    const c = $(id);
    c.addEventListener('pointerdown', (e) => onDown(id, e));
    c.addEventListener('pointermove', (e) => onMove(id, e));
    c.addEventListener('pointerup', () => onUp());
    c.addEventListener('pointercancel', () => onUp());
  }
  document.addEventListener('keydown', (e) => {
    if (e.target.tagName === 'INPUT' || e.target.tagName === 'SELECT') return;
    if (e.key === 'Escape') { S.pending = null; renderAll(); }
    if (e.key === 'Delete' || e.key === 'Backspace') {
      if (S.tool === 'roi' && S.roi.length) { S.roi.pop(); S.roiDirty = true; renderAll(); e.preventDefault(); }
      else if (S.tool === 'points' && S.sel >= 0) { removePair(S.sel); e.preventDefault(); }
    }
  });
  window.addEventListener('resize', draw);
  window.addEventListener('beforeunload', (e) => { if (dirty()) e.preventDefault(); });
}

const dirty = () => S.pairsDirty || S.roiDirty;

function setTool(t) {
  S.tool = t;
  S.pending = null;
  $('tool-points').classList.toggle('on', t === 'points');
  $('tool-roi').classList.toggle('on', t === 'roi');
  $('tool-points').setAttribute('aria-selected', t === 'points');
  $('tool-roi').setAttribute('aria-selected', t === 'roi');
  renderAll();
}

function eventPos(id, e) {
  const r = $(id).getBoundingClientRect();
  return { px: e.clientX - r.left, py: e.clientY - r.top };
}

// hit finds the marker under a canvas position: {kind: 'pair'|'roi', i}.
function hit(id, px, py) {
  const v = S.views[id];
  if (!v) return null;
  const near = (x, y) => Math.hypot(x - px, y - py) <= HIT;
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

function onDown(id, e) {
  const v = S.views[id];
  if (!v) return;
  const { px, py } = eventPos(id, e);
  const h = hit(id, px, py);
  if (h) {
    S.drag = { id, ...h };
    if (h.kind === 'pair') S.sel = h.i;
    $(id).setPointerCapture(e.pointerId);
    renderAll();
    return;
  }
  const p = v.inv(px, py);
  if (!v.inside(p)) return;
  if (S.tool === 'roi') {
    if (id !== 'img') return;
    S.roi.push(round(p, 0));
    S.roiDirty = true;
    renderAll();
    return;
  }
  const side = id === 'img' ? 'image' : 'world';
  const q = round(p, side === 'image' ? 0 : 2);
  if (S.pending && S.pending.side !== side) {
    const pair = side === 'image' ? { image: q, world: S.pending.p } : { image: S.pending.p, world: q };
    S.pairs.push(pair);
    S.sel = S.pairs.length - 1;
    S.pending = null;
    S.pairsDirty = true;
    scheduleFit();
  } else {
    S.pending = { side, p: q };
  }
  renderAll();
}

function onMove(id, e) {
  if (!S.drag || S.drag.id !== id) return;
  const v = S.views[id];
  const { px, py } = eventPos(id, e);
  const p = v.clamp(v.inv(px, py));
  if (S.drag.kind === 'roi') {
    S.roi[S.drag.i] = round(p, 0);
    S.roiDirty = true;
  } else {
    const side = id === 'img' ? 'image' : 'world';
    S.pairs[S.drag.i][side] = round(p, side === 'image' ? 0 : 2);
    S.pairsDirty = true;
    scheduleFit(120);
  }
  renderAll();
}

function onUp() {
  if (S.drag && S.drag.kind === 'pair') scheduleFit(0);
  S.drag = null;
}

function removePair(i) {
  S.pairs.splice(i, 1);
  S.sel = -1;
  S.pairsDirty = true;
  scheduleFit(0);
  renderAll();
}

function round(p, d) {
  const k = 10 ** d;
  return { x: Math.round(p.x * k) / k, y: Math.round(p.y * k) / k };
}

// ---------- fit (server dry run, REQ-012-2) ----------
function scheduleFit(delay = 250) {
  clearTimeout(S.fitTimer);
  S.fitTimer = setTimeout(fit, delay);
}

async function fit() {
  const seq = ++S.fitSeq;
  if (S.pairs.length < 4) {
    S.fit = null; S.fitErr = '';
    renderAll();
    return;
  }
  try {
    const res = await json(`/v1/cameras/${encodeURIComponent(S.cam.id)}/calibration?dry_run=true`, {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ points: S.pairs }),
    });
    if (seq !== S.fitSeq) return; // a newer fit is on its way
    S.fit = res; S.fitErr = '';
  } catch (e) {
    if (seq !== S.fitSeq) return;
    S.fit = null; S.fitErr = e.message;
  }
  renderAll();
}

// outliers flags, when the fit is not good, the pairs whose removal at least halves the RMS of
// the rest (REQ-012-2). The fit's own per-pair errors would also blame good pairs, because a
// least-squares fit spreads one bad pair's error over all of them.
function outliers() {
  const without = S.fit?.without_rms_m || [];
  const rms = S.fit?.rms_error_m;
  if (without.length < 5 || rms < 0.3) return new Set();
  return new Set(without.flatMap((r, i) => (r >= 0 && r < rms / 2 ? [i] : [])));
}

// ---------- save (REQ-012-4) ----------
async function save() {
  const btn = $('save');
  btn.disabled = true;
  const before = S.coverage.coverage_pct;
  try {
    const id = encodeURIComponent(S.cam.id);
    if (S.pairsDirty && S.pairs.length >= 4) {
      await json(`/v1/cameras/${id}/calibration`, {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ points: S.pairs }),
      });
      S.pairsDirty = false;
    }
    if (S.roiDirty) {
      if (S.roi.length > 0 && S.roi.length < 3) throw new Error('an ROI needs at least 3 vertices');
      await json(`/v1/cameras/${id}/roi`, {
        method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ polygon: S.roi }),
      });
      S.roiDirty = false;
    }
    [S.cam, S.coverage] = await Promise.all([
      json(`/v1/cameras/${id}`), json(`/v1/floors/${encodeURIComponent(S.cam.floor_id)}/coverage`),
    ]);
    S.floor.cameras = S.floor.cameras.map((c) => (c.id === S.cam.id ? S.cam : c));
    $('cov').textContent = `${fmt(before, 1)}% → ${fmt(S.coverage.coverage_pct, 1)}%`;
    $('save-msg').textContent = 'Saved. The vision-worker applies it within 15 s.';
    scheduleFit(0); // the fitted FOV now reflects the saved ROI
  } catch (e) {
    $('save-msg').textContent = `Not saved: ${e.message}`;
  }
  renderAll();
}

// ---------- rendering ----------
function renderAll() {
  renderPairs();
  renderQuality();
  renderROIInfo();
  const n = S.pairs.length;
  $('hint').textContent = S.tool === 'roi'
    ? 'Click to add ROI vertices around the floor area to analyse; drag a vertex to move it; Delete removes the last one.'
    : S.pending
      ? `Now click the matching point on the ${S.pending.side === 'image' ? 'floor plan' : 'snapshot'} (Esc cancels).`
      : 'Click a floor feature on the snapshot, then the same feature on the floor plan (tile corners, door edges, markers). Spread points across the floor.';
  $('pending').textContent = S.pending ? `Pair ${n + 1}: ${S.pending.side === 'image' ? 'image' : 'floor'} point placed.` : '';
  $('save').disabled = !((S.pairsDirty && n >= 4 && S.fit) || S.roiDirty);
  draw();
}

function renderPairs() {
  const out = outliers();
  $('pairs').innerHTML = S.pairs.map((p, i) => {
    const err = S.fit?.errors_m?.[i];
    const flag = out.has(i) ? ` <span class="flag" title="Without this pair the others fit to ±${fmt(S.fit.without_rms_m[i])} m">⚠</span>` : '';
    return `<tr class="${i === S.sel ? 'sel' : ''}" data-i="${i}">
      <td>${i + 1}</td><td>${fmt(p.image.x, 0)}, ${fmt(p.image.y, 0)}</td><td>${fmt(p.world.x)}, ${fmt(p.world.y)}</td>
      <td>${err == null ? '–' : `${fmt(err)} m`}${flag}</td>
      <td><button class="link" data-del="${i}" aria-label="Delete pair ${i + 1}">✕</button></td></tr>`;
  }).join('') || '<tr><td colspan="5" class="muted">No pairs yet.</td></tr>';
  for (const tr of $('pairs').querySelectorAll('tr[data-i]')) {
    tr.addEventListener('click', (e) => {
      const del = e.target.closest('[data-del]');
      if (del) { removePair(Number(del.dataset.del)); return; }
      S.sel = Number(tr.dataset.i);
      renderAll();
    });
  }
}

function renderQuality() {
  const q = $('quality'), sub = $('quality-sub');
  if (S.fitErr) { q.innerHTML = '–'; sub.textContent = `Cannot fit: ${S.fitErr}`; return; }
  if (!S.fit) {
    q.innerHTML = '–';
    sub.textContent = `Add at least 4 point pairs (${S.pairs.length} so far).`;
    return;
  }
  const rms = S.fit.rms_error_m;
  const r = QUALITY.find((x) => rms < x.max);
  q.innerHTML = `<span class="sdot" style="color:${r.color}" aria-hidden="true">${r.icon}</span> ${r.label} <b>±${fmt(rms)} m</b> RMS`;
  const out = [...outliers()];
  sub.textContent = `${S.pairs.length} pairs. Good < 0.3 m, acceptable < 0.5 m.` +
    out.map((i) => ` ⚠ Pair ${i + 1} looks wrong: without it the others fit to ±${fmt(S.fit.without_rms_m[i])} m. Check or delete it.`).join('') +
    (S.pairs.length < 6 ? ' More pairs, spread out, make the fit robust.' : '');
}

function renderROIInfo() {
  const n = S.roi.length;
  $('roi-info').textContent = n === 0 ? 'Whole image.' : n < 3 ? `${n} vertex${n > 1 ? 'es' : ''}: add at least 3.` :
    `${n} vertices. Detections with feet outside are ignored, and the field of view shrinks to match.`;
}

function setupCanvas(id) {
  const c = $(id);
  const r = c.getBoundingClientRect();
  const dpr = window.devicePixelRatio || 1;
  c.width = Math.round(r.width * dpr);
  c.height = Math.round(r.height * dpr);
  const ctx = c.getContext('2d');
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  ctx.clearRect(0, 0, r.width, r.height);
  return { ctx, W: r.width, H: r.height };
}

function draw() {
  if (!S.cam || !S.floor) return;
  drawImage();
  drawPlan();
}

function marker(ctx, x, y, n, selected, pending) {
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

function drawImage() {
  const { ctx, W, H } = setupCanvas('img');
  const iw = S.cam.image_w, ih = S.cam.image_h, pad = 8;
  const s = Math.min((W - 2 * pad) / iw, (H - 2 * pad) / ih);
  const ox = (W - iw * s) / 2, oy = (H - ih * s) / 2;
  const v = {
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
    const f = S.floor;
    const x0 = Math.ceil(f.origin_x), x1 = Math.floor(f.origin_x + f.width_m);
    const y0 = Math.ceil(f.origin_y), y1 = Math.floor(f.origin_y + f.height_m);
    ctx.save();
    ctx.beginPath(); ctx.rect(ox, oy, iw * s, ih * s); ctx.clip();
    ctx.strokeStyle = 'rgba(255, 214, 0, 0.75)';
    ctx.lineWidth = 1;
    const seg = (ax, ay, bx, by) => {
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

  // ROI: darken outside, outline inside.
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

function geomPolys(g) {
  if (!g) return [];
  if (g.type === 'Polygon') return [g.coordinates];
  if (g.type === 'MultiPolygon') return g.coordinates;
  return [];
}
function tracePolys(ctx, g, v) {
  ctx.beginPath();
  for (const poly of geomPolys(g)) for (const ring of poly) {
    ring.forEach(([x, y], i) => (i ? ctx.lineTo(v.X(x), v.Y(y)) : ctx.moveTo(v.X(x), v.Y(y))));
    ctx.closePath();
  }
}

function drawPlan() {
  const f = S.floor;
  const { ctx, W, H } = setupCanvas('plan');
  const pad = 16;
  const s = Math.min((W - 2 * pad) / f.width_m, (H - 2 * pad) / f.height_m);
  const ox = (W - f.width_m * s) / 2, oy = (H - f.height_m * s) / 2;
  const v = {
    X: (x) => ox + (x - f.origin_x) * s,
    Y: (y) => H - oy - (y - f.origin_y) * s, // y up, as on the map
    inv: (px, py) => ({ x: (px - ox) / s + f.origin_x, y: (H - oy - py) / s + f.origin_y }),
    inside: (p) => p.x >= f.origin_x && p.y >= f.origin_y && p.x <= f.origin_x + f.width_m && p.y <= f.origin_y + f.height_m,
    clamp: (p) => ({
      x: Math.max(f.origin_x, Math.min(f.origin_x + f.width_m, p.x)),
      y: Math.max(f.origin_y, Math.min(f.origin_y + f.height_m, p.y)),
    }),
  };
  S.views.plan = v;
  tracePolys(ctx, f.walkable, v);
  ctx.fillStyle = '#f4f4f4';
  ctx.fill('evenodd');
  // 1 m grid, recessive
  ctx.strokeStyle = '#ececec';
  ctx.lineWidth = 1;
  ctx.beginPath();
  for (let x = Math.ceil(f.origin_x); x <= f.origin_x + f.width_m; x++) { ctx.moveTo(v.X(x), v.Y(f.origin_y)); ctx.lineTo(v.X(x), v.Y(f.origin_y + f.height_m)); }
  for (let y = Math.ceil(f.origin_y); y <= f.origin_y + f.height_m; y++) { ctx.moveTo(v.X(f.origin_x), v.Y(y)); ctx.lineTo(v.X(f.origin_x + f.width_m), v.Y(y)); }
  ctx.stroke();
  ctx.strokeStyle = '#b5b5b5';
  for (const z of f.zones) { tracePolys(ctx, z.geometry, v); ctx.stroke(); }
  if (f.walls && f.walls.coordinates) {
    ctx.strokeStyle = '#2b2b2b'; ctx.lineWidth = 2; ctx.lineCap = 'round';
    ctx.beginPath();
    for (const line of f.walls.coordinates) line.forEach(([x, y], i) => (i ? ctx.lineTo(v.X(x), v.Y(y)) : ctx.moveTo(v.X(x), v.Y(y))));
    ctx.stroke();
  }
  // stored FOV (grey) and fitted FOV (dashed accent)
  ctx.fillStyle = 'rgba(120,120,120,0.10)';
  tracePolys(ctx, S.cam.fov, v); ctx.fill('evenodd');
  if (S.fit?.fov) {
    ctx.strokeStyle = ACCENT; ctx.lineWidth = 1.5; ctx.setLineDash([5, 3]);
    tracePolys(ctx, S.fit.fov, v); ctx.stroke();
    ctx.setLineDash([]);
  }
  // camera
  const cx = v.X(S.cam.position.x), cy = v.Y(S.cam.position.y);
  ctx.beginPath(); ctx.arc(cx, cy, 5, 0, 2 * Math.PI);
  ctx.fillStyle = '#191919'; ctx.fill(); ctx.strokeStyle = '#fff'; ctx.lineWidth = 2; ctx.stroke();
  if (S.tool !== 'points') return;
  // residuals: where each image point lands under the fit, joined to its clicked floor point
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

init();
