// Floor editor (SPEC-016 REQ-016-10). Vanilla JS + canvas, no build step (ADR-005).
// The geometry (walls and zones) is one document saved with the version it was read at; a 409
// means someone else saved first. Plan images are georeferenced by point pairs, previewed as a
// dry run. Imports only convert: their walls and zones are added to the document here.
'use strict';

const $ = (id) => document.getElementById(id);
const ACCENT = '#257de0';
const SEL = '#0e3d7e';
// Reserved status hues, always with an icon and a label in the panels.
const BAD = '#dc3c3d';
const WARN = { color: '#fbb315', icon: '▲', label: 'Warning' };
const CRIT = { color: BAD, icon: '■', label: 'Problem' };
const KINDS = ['entrance', 'corridor', 'hall', 'cafeteria', 'study', 'office', 'other'];
const HIT = 9;  // px
const SNAP = 10; // px

const S = {
  floorId: null, floor: null, geom: null, dirty: false, tool: 'select',
  sel: null,     // {type: 'wall'|'zone', i}
  drag: null,    // {type: 'end', i, end} | {type: 'vert', i, k} | {type: 'pan', x, y, px, py} | {type: 'gpt', i}
  draft: null,   // wall tool: {a: [x, y]}; zone tool: {pts: [[x, y], ...]}
  cursor: null,  // mouse position on the canvas, px
  shift: false,
  cams: { floor: { zoom: 1, x: 0, y: 0 }, image: { zoom: 1, x: 0, y: 0 } },
  view: null, mode: 'floor',
  planImg: null,
  georef: { points: [], fit: null, err: '', pick: -1, sel: -1, seq: 0, timer: null },
  problems: [], warnings: [],
  importFile: null, importRes: null, importErr: null,
};

async function api(path, opts) {
  const r = await CV.fetch(path, opts); // signs in again on 401 (REQ-013-9)
  if (!r.ok) {
    const body = await r.json().catch(() => ({}));
    const e = new Error(body.error || `${r.status} ${r.statusText}`);
    e.status = r.status; e.body = body;
    throw e;
  }
  return r;
}
const json = async (path, opts) => (await api(path, opts)).json();
const status = (msg) => { $('status').textContent = msg || ''; };
const fmt = (v, d = 2) => (v == null || isNaN(v) ? '–' : Number(v).toFixed(d));
const esc = (s) => String(s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const round = (v) => Math.round(v * 1000) / 1000;
const floorURL = (p = '') => `/v1/floors/${encodeURIComponent(S.floorId)}${p}`;

// ---------- bootstrap ----------
async function init() {
  wire();
  try { await CV.whoami($('user')); } catch (e) { status(e.message); return; }
  if (!CV.can('config:write')) { // REQ-013-9; the gateway enforces it too
    status('Editing floors needs the admin role.');
    document.querySelector('main').hidden = true;
    $('save').hidden = true; $('tools').hidden = true;
    return;
  }
  let sites;
  try { sites = await json('/v1/sites'); } catch (e) { status(`API error: ${e.message}`); return; }
  const sel = $('floor');
  for (const s of sites) for (const b of s.buildings) for (const f of b.floors) {
    sel.add(new Option(`${s.name} › ${b.name} › ${f.name}`, f.id));
  }
  if (!sel.options.length) { status('No floors in your scope.'); return; }
  const want = new URLSearchParams(location.search).get('floor');
  if (want && [...sel.options].some((o) => o.value === want)) sel.value = want;
  await loadFloor(sel.value);
}

async function loadFloor(id) {
  let floor, geom;
  try {
    [floor, geom] = await Promise.all([json(`/v1/floors/${encodeURIComponent(id)}`), json(`/v1/floors/${encodeURIComponent(id)}/geometry`)]);
  } catch (e) { status(`Could not load floor: ${e.message}`); return; }
  S.floorId = id; S.floor = floor; S.geom = geom;
  S.dirty = false; S.sel = null; S.draft = null; S.problems = []; S.warnings = [];
  S.cams = { floor: { zoom: 1, x: 0, y: 0 }, image: { zoom: 1, x: 0, y: 0 } };
  S.georef = { points: [], fit: null, err: '', pick: -1, sel: -1, seq: 0, timer: null };
  S.importRes = null; S.importErr = null;
  try { if (floor.plan?.points) S.georef.points = JSON.parse(JSON.stringify(floor.plan.points)); } catch { /* none */ }
  $('back').href = `./?floor=${encodeURIComponent(id)}`;
  history.replaceState(null, '', `?floor=${encodeURIComponent(id)}`);
  hideBanner();
  loadPlanImage();
  if (S.georef.points.length) scheduleFit();
  renderAll();
  status('');
}

// refreshFloor refetches cameras, FOVs and plan metadata; the geometry being edited is kept.
async function refreshFloor() {
  try { S.floor = await json(floorURL()); } catch (e) { status(`Could not refresh: ${e.message}`); }
  draw();
}

function loadPlanImage() {
  const p = S.floor.plan;
  S.planImg = null;
  if (!p) return;
  const img = new Image();
  const id = S.floorId;
  img.onload = () => { if (S.floorId === id) { S.planImg = img; renderAll(); } };
  img.src = `${floorURL('/plan/image')}?v=${encodeURIComponent(p.updated_at)}`;
}

// ---------- controls ----------
function wire() {
  $('floor').onchange = async (e) => {
    if (S.dirty && !confirm('Discard the unsaved changes to this floor?')) { e.target.value = S.floorId; return; }
    await loadFloor(e.target.value);
  };
  for (const b of $('tools').querySelectorAll('button')) b.onclick = () => setTool(b.dataset.tool);
  $('save').onclick = save;
  $('show-plan').onchange = draw;
  $('show-fov').onchange = draw;
  $('plan-file').onchange = (e) => { const f = e.target.files[0]; e.target.value = ''; if (f) uploadPlan(f); };
  $('imp-file').onchange = (e) => { const f = e.target.files[0]; e.target.value = ''; if (f) { S.importFile = f; runImport(null); } };
  $('georef-kind').onchange = scheduleFit;
  $('georef-preview').onchange = () => { S.mode = viewMode(); draw(); };
  $('georef-save').onclick = saveGeoref;
  window.addEventListener('beforeunload', (e) => { if (S.dirty) { e.preventDefault(); e.returnValue = ''; } });
  window.addEventListener('resize', draw);
  const c = $('map');
  c.addEventListener('pointerdown', onDown);
  c.addEventListener('pointermove', onMove);
  c.addEventListener('pointerup', onUp);
  c.addEventListener('pointerleave', () => { S.cursor = null; draw(); });
  c.addEventListener('dblclick', onDblClick);
  c.addEventListener('contextmenu', (e) => { e.preventDefault(); S.draft = null; draw(); });
  c.addEventListener('wheel', onWheel, { passive: false });
  window.addEventListener('keydown', onKey);
  window.addEventListener('keyup', (e) => { if (e.key === 'Shift') { S.shift = false; draw(); } });
}

function setTool(t) {
  S.tool = t; S.draft = null; S.georef.pick = -1;
  for (const b of $('tools').querySelectorAll('button')) {
    b.classList.toggle('on', b.dataset.tool === t);
    b.setAttribute('aria-selected', b.dataset.tool === t);
  }
  renderAll();
}

function viewMode() {
  if (S.tool === 'georef' && S.planImg && S.georef.pick < 0 && !$('georef-preview').checked) return 'image';
  return 'floor';
}

function markDirty(structural) {
  if (structural) S.problems = []; // indexes have shifted
  S.dirty = true;
  $('save').disabled = false;
  renderPanels();
  draw();
}

// ---------- views ----------
function makeView(W, H) {
  const pad = 28;
  if (S.mode === 'image') {
    const img = S.planImg, cam = S.cams.image;
    const s = Math.min((W - 2 * pad) / img.width, (H - 2 * pad) / img.height) * cam.zoom;
    const ox = (W - img.width * s) / 2 + cam.x, oy = (H - img.height * s) / 2 + cam.y;
    return { s, X: (u) => ox + u * s, Y: (v) => oy + v * s, inv: (px, py) => [(px - ox) / s, (py - oy) / s] };
  }
  const g = S.geom.grid, cam = S.cams.floor;
  const s = Math.min((W - 2 * pad) / g.width_m, (H - 2 * pad) / g.height_m) * cam.zoom;
  const ox = (W - g.width_m * s) / 2 + cam.x, oy = (H - g.height_m * s) / 2 - cam.y;
  return {
    s,
    X: (x) => ox + (x - g.origin_x) * s,
    Y: (y) => H - oy - (y - g.origin_y) * s, // y up
    inv: (px, py) => [(px - ox) / s + g.origin_x, (H - oy - py) / s + g.origin_y],
  };
}

function onWheel(e) {
  e.preventDefault();
  if (!S.view) return;
  const cam = S.cams[S.mode];
  const r = $('map').getBoundingClientRect();
  const px = e.clientX - r.left, py = e.clientY - r.top;
  const [wx, wy] = S.view.inv(px, py);
  cam.zoom = Math.max(0.5, Math.min(40, cam.zoom * Math.exp(-e.deltaY * 0.0015)));
  const v = makeView(r.width, r.height);
  // Keep the point under the cursor where it was.
  cam.x += px - v.X(wx);
  cam.y += S.mode === 'image' ? py - v.Y(wy) : -(py - v.Y(wy));
  draw();
}

// ---------- geometry helpers ----------
function distSeg(px, py, ax, ay, bx, by) {
  const dx = bx - ax, dy = by - ay, L = dx * dx + dy * dy;
  const t = L ? Math.max(0, Math.min(1, ((px - ax) * dx + (py - ay) * dy) / L)) : 0;
  return { d: Math.hypot(px - (ax + t * dx), py - (ay + t * dy)), t };
}
function inRing(ring, x, y) {
  let inside = false;
  for (let i = 0, j = ring.length - 1; i < ring.length; j = i++) {
    const [xi, yi] = ring[i], [xj, yj] = ring[j];
    if ((yi > y) !== (yj > y) && x < ((xj - xi) * (y - yi)) / (yj - yi) + xi) inside = !inside;
  }
  return inside;
}
function ringArea(ring) {
  let a = 0;
  for (let i = 0, j = ring.length - 1; i < ring.length; j = i++) a += ring[j][0] * ring[i][1] - ring[i][0] * ring[j][1];
  return Math.abs(a) / 2;
}
function ringCentroid(ring) {
  let x = 0, y = 0;
  for (const p of ring) { x += p[0]; y += p[1]; }
  return [x / ring.length, y / ring.length];
}

// snap returns the floor point under the cursor, snapped to wall endpoints and zone vertices
// within SNAP px, or with Shift to 0°/90° from anchor.
function snap(px, py, anchor, skip) {
  const v = S.view;
  let best = null, bd = SNAP;
  const consider = (x, y, key) => {
    if (key === skip) return;
    const d = Math.hypot(v.X(x) - px, v.Y(y) - py);
    if (d < bd) { bd = d; best = [x, y]; }
  };
  S.geom.walls.forEach((w, i) => { consider(w[0], w[1], `w${i}:0`); consider(w[2], w[3], `w${i}:1`); });
  S.geom.zones.forEach((z, i) => z.polygon.forEach((p, k) => consider(p[0], p[1], `z${i}:${k}`)));
  if (best) return { p: best, snapped: true };
  let [x, y] = v.inv(px, py);
  if (S.shift && anchor) {
    if (Math.abs(x - anchor[0]) > Math.abs(y - anchor[1])) y = anchor[1]; else x = anchor[0];
  }
  return { p: [round(x), round(y)], snapped: false };
}

function hitWall(px, py) {
  const v = S.view;
  let best = -1, bd = HIT, bt = 0;
  S.geom.walls.forEach((w, i) => {
    const { d, t } = distSeg(px, py, v.X(w[0]), v.Y(w[1]), v.X(w[2]), v.Y(w[3]));
    if (d < bd) { bd = d; best = i; bt = t; }
  });
  return best < 0 ? null : { i: best, t: bt };
}
function hitEnd(px, py) {
  const v = S.view;
  const sel = S.sel?.type === 'wall' ? [S.sel.i] : [];
  const order = [...sel, ...S.geom.walls.keys()];
  for (const i of order) {
    const w = S.geom.walls[i];
    for (const end of [0, 1]) {
      if (Math.hypot(v.X(w[2 * end]) - px, v.Y(w[2 * end + 1]) - py) < HIT) return { i, end };
    }
  }
  return null;
}
function hitVert(px, py) {
  if (S.sel?.type !== 'zone') return null;
  const v = S.view, z = S.geom.zones[S.sel.i];
  for (let k = 0; k < z.polygon.length; k++) {
    if (Math.hypot(v.X(z.polygon[k][0]) - px, v.Y(z.polygon[k][1]) - py) < HIT) return { i: S.sel.i, k };
  }
  return null;
}
function hitZone(px, py) {
  const [x, y] = S.view.inv(px, py);
  for (let i = S.geom.zones.length - 1; i >= 0; i--) if (inRing(S.geom.zones[i].polygon, x, y)) return i;
  return -1;
}

// ---------- pointer ----------
function pos(e) {
  const r = $('map').getBoundingClientRect();
  return [e.clientX - r.left, e.clientY - r.top];
}

function onDown(e) {
  if (!S.view) return;
  $('map').focus();
  const [px, py] = pos(e);
  S.shift = e.shiftKey;
  if (e.button === 1 || (e.button === 0 && e.altKey && !(S.sel?.type === 'zone' && hitVert(px, py)))) {
    startPan(e, px, py);
    return;
  }
  if (e.button !== 0) return;
  if (S.mode === 'image') { downImage(e, px, py); return; }
  if (S.georef.pick >= 0) { // pick a control point's floor position
    const { p } = snap(px, py);
    S.georef.points[S.georef.pick].floor = { x: p[0], y: p[1] };
    S.georef.pick = -1;
    S.mode = viewMode();
    renderPanels(); scheduleFit(); draw();
    return;
  }
  switch (S.tool) {
    case 'wall': clickWall(px, py); break;
    case 'zone': clickZone(px, py); break;
    case 'door': clickDoor(px, py); break;
    default: downSelect(e, px, py);
  }
}

function startPan(e, px, py) {
  const cam = S.cams[S.mode];
  S.drag = { type: 'pan', x: cam.x, y: cam.y, px, py };
  $('map').setPointerCapture(e.pointerId);
}

function downSelect(e, px, py) {
  const vert = hitVert(px, py);
  if (vert) {
    if (e.altKey) return;
    S.drag = { type: 'vert', ...vert, moved: false };
    $('map').setPointerCapture(e.pointerId);
    return;
  }
  const end = hitEnd(px, py);
  if (end) {
    S.sel = { type: 'wall', i: end.i };
    S.drag = { type: 'end', ...end, moved: false };
    $('map').setPointerCapture(e.pointerId);
    renderPanels(); draw();
    return;
  }
  const w = hitWall(px, py);
  if (w) { S.sel = { type: 'wall', i: w.i }; renderPanels(); draw(); return; }
  const z = hitZone(px, py);
  if (z >= 0) { S.sel = { type: 'zone', i: z }; renderPanels(); draw(); return; }
  S.sel = null;
  renderPanels();
  startPan(e, px, py);
}

function clickWall(px, py) {
  if (!S.draft) {
    S.draft = { a: snap(px, py).p };
  } else {
    const b = snap(px, py, S.draft.a).p;
    if (Math.hypot(b[0] - S.draft.a[0], b[1] - S.draft.a[1]) >= 0.01) {
      S.geom.walls.push([S.draft.a[0], S.draft.a[1], b[0], b[1]]);
      S.sel = { type: 'wall', i: S.geom.walls.length - 1 };
      S.draft = { a: b };
      markDirty(true);
      return;
    }
  }
  draw();
}

function clickZone(px, py) {
  const d = S.draft || (S.draft = { pts: [] });
  const v = S.view;
  if (d.pts.length >= 3 && Math.hypot(v.X(d.pts[0][0]) - px, v.Y(d.pts[0][1]) - py) < HIT) { closeZone(); return; }
  d.pts.push(snap(px, py, d.pts[d.pts.length - 1]).p);
  draw();
}

function closeZone() {
  const d = S.draft;
  if (!d || d.pts.length < 3) return;
  const ids = new Set(S.geom.zones.map((z) => z.id));
  let n = S.geom.zones.length + 1;
  while (ids.has(`zone-${n}`)) n++;
  S.geom.zones.push({ id: `zone-${n}`, name: `Zone ${n}`, kind: 'other', capacity: 0, polygon: d.pts });
  S.draft = null;
  S.sel = { type: 'zone', i: S.geom.zones.length - 1 };
  setTool('select');
  markDirty(true);
  // After the click's own default focus (the canvas) has happened.
  setTimeout(() => {
    const name = document.querySelector('#sel-body [data-f="name"]');
    if (name) { name.focus(); name.select(); }
  }, 0);
}

// clickDoor cuts a gap of the given width, centred where the wall was clicked.
function clickDoor(px, py) {
  const h = hitWall(px, py);
  if (!h) { status('Click on a wall to cut a door.'); return; }
  const width = Number($('door-w').value);
  if (!(width > 0)) { status('Enter a door width.'); return; }
  const w = S.geom.walls[h.i];
  const L = Math.hypot(w[2] - w[0], w[3] - w[1]);
  const c = h.t * L, a = c - width / 2, b = c + width / 2;
  if (a <= 0.01 && b >= L - 0.01) { status(`The door (${fmt(width)} m) is as wide as the wall (${fmt(L)} m): delete the wall instead.`); return; }
  const at = (d) => [round(w[0] + ((w[2] - w[0]) * d) / L), round(w[1] + ((w[3] - w[1]) * d) / L)];
  const pieces = [];
  if (a > 0.01) pieces.push([w[0], w[1], ...at(a)]);
  if (b < L - 0.01) pieces.push([...at(b), w[2], w[3]]);
  S.geom.walls.splice(h.i, 1, ...pieces);
  S.sel = null;
  status(`Cut a ${fmt(width)} m door.`);
  markDirty(true);
}

function onMove(e) {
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
    const [u, v] = S.view.inv(px, py);
    S.georef.points[d.i].source = { x: round(u), y: round(v) };
    d.moved = true;
    draw();
    return;
  }
  if (d.type === 'end') {
    const w = S.geom.walls[d.i];
    const other = [w[2 * (1 - d.end)], w[2 * (1 - d.end) + 1]];
    const { p } = snap(px, py, other, `w${d.i}:${d.end}`);
    w[2 * d.end] = p[0]; w[2 * d.end + 1] = p[1];
  } else if (d.type === 'vert') {
    const { p } = snap(px, py, null, `z${d.i}:${d.k}`);
    S.geom.zones[d.i].polygon[d.k] = p;
  }
  if (!d.moved) { d.moved = true; S.dirty = true; $('save').disabled = false; }
  draw();
}

function onUp() {
  const d = S.drag;
  S.drag = null;
  if (d?.type === 'gpt' && d.moved) { renderPanels(); scheduleFit(); }
  if ((d?.type === 'end' || d?.type === 'vert') && d.moved) markDirty(false);
}

function onDblClick(e) {
  if (S.mode !== 'floor' || S.tool !== 'select' || S.sel?.type !== 'zone') return;
  // Double-click on an edge of the selected zone adds a vertex there.
  const [px, py] = pos(e);
  const v = S.view, z = S.geom.zones[S.sel.i], n = z.polygon.length;
  for (let k = 0; k < n; k++) {
    const a = z.polygon[k], b = z.polygon[(k + 1) % n];
    if (distSeg(px, py, v.X(a[0]), v.Y(a[1]), v.X(b[0]), v.Y(b[1])).d < HIT) {
      const [x, y] = v.inv(px, py);
      z.polygon.splice(k + 1, 0, [round(x), round(y)]);
      markDirty(false);
      return;
    }
  }
}

function onKey(e) {
  if (e.target.matches('input, select, textarea')) return;
  if (e.key === 'Shift') { S.shift = true; draw(); return; }
  if (e.key === 'Escape') { S.draft = null; S.georef.pick = -1; S.mode = viewMode(); draw(); return; }
  if (e.key === 'Enter' && S.tool === 'zone') { closeZone(); return; }
  if (e.key === 'Backspace' && S.tool === 'zone' && S.draft?.pts.length) { S.draft.pts.pop(); draw(); e.preventDefault(); return; }
  if ((e.key === 'Delete' || e.key === 'Backspace') && S.mode === 'image' && S.georef.sel >= 0) {
    removePoint(S.georef.sel); e.preventDefault(); return;
  }
  if ((e.key === 'Delete' || e.key === 'Backspace') && S.sel) { deleteSelection(); e.preventDefault(); }
}

function deleteSelection() {
  if (!S.sel) return;
  if (S.sel.type === 'wall') S.geom.walls.splice(S.sel.i, 1);
  else S.geom.zones.splice(S.sel.i, 1);
  S.sel = null;
  markDirty(true);
}

// ---------- georeferencing (REQ-016-3) ----------
function downImage(e, px, py) {
  const v = S.view, pts = S.georef.points;
  for (let i = 0; i < pts.length; i++) {
    if (Math.hypot(v.X(pts[i].source.x) - px, v.Y(pts[i].source.y) - py) < HIT) {
      S.georef.sel = i;
      S.drag = { type: 'gpt', i, moved: false };
      $('map').setPointerCapture(e.pointerId);
      renderPanels(); draw();
      return;
    }
  }
  const [u, w] = v.inv(px, py);
  if (u < 0 || w < 0 || u > S.planImg.width || w > S.planImg.height) { startPan(e, px, py); return; }
  pts.push({ source: { x: round(u), y: round(w) }, floor: null });
  S.georef.sel = pts.length - 1;
  renderPanels(); draw();
  const input = document.querySelector(`#georef-points input[data-i="${pts.length - 1}"][data-c="x"]`);
  if (input) input.focus();
}

function removePoint(i) {
  S.georef.points.splice(i, 1);
  S.georef.sel = -1;
  renderPanels(); scheduleFit(); draw();
}

function completePoints() {
  const idx = [], pts = [];
  S.georef.points.forEach((p, i) => {
    if (p.floor && Number.isFinite(p.floor.x) && Number.isFinite(p.floor.y)) { idx.push(i); pts.push(p); }
  });
  return { idx, pts };
}

function scheduleFit() {
  clearTimeout(S.georef.timer);
  S.georef.timer = setTimeout(runFit, 250);
}

// runFit asks the server for the fit as a dry run: nothing is stored.
async function runFit() {
  const g = S.georef, seq = ++g.seq;
  const kind = $('georef-kind').value;
  const { idx, pts } = completePoints();
  const need = kind === 'affine' ? 3 : 2;
  if (pts.length < need) {
    g.fit = null; g.err = `${need - pts.length} more point${need - pts.length > 1 ? 's' : ''} with a floor position needed.`;
    renderPanels(); draw();
    return;
  }
  try {
    const fit = await json(floorURL('/plan/georef'), {
      method: 'PUT', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ transform: kind, points: pts, dry_run: true }),
    });
    if (seq !== g.seq) return;
    fit.idx = idx;
    g.fit = fit; g.err = '';
  } catch (e) {
    if (seq !== g.seq) return;
    g.fit = null; g.err = e.message;
  }
  renderPanels(); draw();
}

async function saveGeoref() {
  const { pts } = completePoints();
  try {
    const fit = await json(floorURL('/plan/georef'), {
      method: 'PUT', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ transform: $('georef-kind').value, points: pts }),
    });
    status(`Georeference saved: RMS error ${fmt(fit.rms_error_m)} m.`);
    await refreshFloor();
    renderPanels();
  } catch (e) { status(`Could not save the georeference: ${e.message}`); }
}

// worstPoint is the point whose removal improves the fit most (leave-one-out), when it matters.
function worstPoint(fit) {
  if (!fit || !fit.without_rms_m || fit.rms_error_m < 0.05) return -1;
  let best = 0;
  fit.without_rms_m.forEach((v, i) => { if (v < fit.without_rms_m[best]) best = i; });
  return fit.idx[best];
}

// ---------- plan upload (REQ-016-2) ----------
async function uploadPlan(file) {
  if (file.size > 20 * 1024 * 1024) { status('The image is larger than 20 MB.'); return; }
  status('Uploading…');
  try {
    const meta = await json(floorURL('/plan'), { method: 'POST', headers: { 'Content-Type': file.type || 'application/octet-stream' }, body: file });
    status(`Plan uploaded: ${meta.width_px} × ${meta.height_px} px. Now georeference it.`);
    S.floor = await json(floorURL());
    S.georef.points = []; S.georef.fit = null;
    loadPlanImage();
    setTool('georef');
  } catch (e) { status(`Upload failed: ${e.status === 413 ? 'the file is larger than 20 MB' : e.message}`); }
}

// ---------- import (REQ-016-4, REQ-016-5) ----------
async function runImport(layers) {
  const f = S.importFile;
  if (!f) return;
  const format = /\.dxf$/i.test(f.name) ? 'dxf' : 'geojson';
  const q = new URLSearchParams({ format });
  if (format === 'dxf' && $('imp-units').value) q.set('units', $('imp-units').value);
  if (layers) q.set('layers', layers.join(','));
  status(`Importing ${f.name}…`);
  S.importRes = null; S.importErr = null;
  try {
    S.importRes = await json(`${floorURL('/import')}?${q}`, { method: 'POST', body: f });
    status('');
  } catch (e) {
    S.importErr = { message: e.message, layers: e.status === 422 ? e.body.layers : null };
    status('');
  }
  renderImport();
}

function layerPicker(counts, checked) {
  const names = Object.keys(counts).sort((a, b) => counts[b] - counts[a]);
  return `<fieldset class="layerpick"><legend>Wall layers</legend>${names.map((n) =>
    `<label><input type="checkbox" value="${esc(n)}" ${checked.includes(n) ? 'checked' : ''}> ${esc(n)} <span class="muted">${counts[n]}</span></label>`).join('')}
    </fieldset><button id="imp-again">Import selected layers</button>`;
}

function renderImport() {
  const box = $('imp-result');
  const r = S.importRes, e = S.importErr;
  if (e) {
    box.innerHTML = `<p class="msg"><span style="color:${CRIT.color}" aria-hidden="true">${CRIT.icon}</span> ${esc(e.message)}</p>
      ${e.layers ? layerPicker(e.layers, []) : ''}`;
  } else if (r) {
    const outside = r.walls_outside.length + r.zones_outside.length;
    box.innerHTML = `<p>${r.walls.length} walls and ${r.zones.length} zones read from ${esc(r.format.toUpperCase())}${r.metres_per_unit ? `, ${r.metres_per_unit} m per unit` : ''}.</p>
      ${[...r.warnings, ...(outside ? [`${outside} item(s) lie outside the floor and will be refused on save.`] : [])].map((w) =>
        `<p class="msg"><span style="color:${WARN.color}" aria-hidden="true">${WARN.icon}</span> ${WARN.label}: ${esc(w)}</p>`).join('')}
      ${r.layers ? layerPicker(r.layers, r.wall_layers || []) : ''}
      <div class="row">
        ${r.walls.length ? '<button id="imp-replace">Replace all walls</button><button id="imp-add">Add walls</button>' : ''}
        ${r.zones.length ? '<button id="imp-zones">Add zones</button>' : ''}
      </div>`;
  } else box.innerHTML = '';
  const again = $('imp-again');
  if (again) again.onclick = () => runImport([...box.querySelectorAll('.layerpick input:checked')].map((i) => i.value));
  const use = (replace) => {
    S.geom.walls = replace ? r.walls.map((w) => [...w]) : S.geom.walls.concat(r.walls.map((w) => [...w]));
    S.sel = null;
    status(`${r.walls.length} walls ${replace ? 'replace the old ones' : 'added'}. Save to keep them.`);
    markDirty(true);
  };
  if ($('imp-replace')) $('imp-replace').onclick = () => use(true);
  if ($('imp-add')) $('imp-add').onclick = () => use(false);
  if ($('imp-zones')) $('imp-zones').onclick = () => {
    const ids = new Set(S.geom.zones.map((z) => z.id));
    for (const z of r.zones) {
      let id = z.id, n = 2;
      while (ids.has(id)) id = `${z.id}-${n++}`;
      ids.add(id);
      S.geom.zones.push({ ...z, id, polygon: z.polygon.map((p) => [...p]) });
    }
    status(`${r.zones.length} zones added. Save to keep them.`);
    markDirty(true);
  };
}

// ---------- save (REQ-016-6) ----------
async function save() {
  const g = S.geom;
  $('save').disabled = true;
  status('Saving…');
  let r, body;
  try {
    r = await CV.fetch(floorURL('/geometry'), {
      method: 'PUT', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ version: g.version, walls: g.walls, zones: g.zones }),
    });
    body = await r.json().catch(() => ({}));
  } catch (e) { status(`Could not save: ${e.message}`); $('save').disabled = false; return; }
  if (r.ok) {
    g.version = body.version;
    S.dirty = false; S.problems = []; S.warnings = body.warnings || [];
    const c = body.change;
    status(`Saved as version ${body.version}: ${c.walls_after} walls, zones +${c.zones_added} −${c.zones_removed} ~${c.zones_changed}; ${body.fovs_recomputed} camera views recomputed.`);
    if (S.warnings.length) showBanner(S.warnings.map((w) => `<p><span style="color:${WARN.color}" aria-hidden="true">${WARN.icon}</span> ${WARN.label}: ${esc(w)}</p>`).join(''));
    else hideBanner();
    await refreshFloor(); // the new FOVs show the walls' effect on coverage
    renderPanels();
    return;
  }
  $('save').disabled = false;
  if (r.status === 409) {
    status('');
    showBanner(`<p><span style="color:${CRIT.color}" aria-hidden="true">${CRIT.icon}</span> Someone else saved this floor while you were editing.
      Reloading shows their version and discards your changes.</p><button id="reload">Reload the floor</button>`);
    $('reload').onclick = () => { S.dirty = false; loadFloor(S.floorId); };
    return;
  }
  if (r.status === 400 && body.problems) {
    S.problems = body.problems;
    status(`Not saved: ${body.problems.length} problem${body.problems.length > 1 ? 's' : ''} to fix.`);
    renderPanels(); draw();
    return;
  }
  status(`Not saved: ${body.error || r.status}`);
}

function showBanner(html) { $('banner').innerHTML = html; $('banner').hidden = false; }
function hideBanner() { $('banner').hidden = true; $('banner').innerHTML = ''; }

// ---------- panels ----------
function renderAll() {
  S.mode = viewMode();
  renderPanels();
  renderImport();
  draw();
}

function renderPanels() {
  const g = S.geom;
  if (!g) return;
  $('floor-meta').textContent = `${g.grid.width_m} × ${g.grid.height_m} m`;
  $('n-walls').textContent = g.walls.length;
  $('n-zones').textContent = g.zones.length;
  $('version').textContent = g.version + (S.dirty ? ' (unsaved changes)' : '');
  $('save').disabled = !S.dirty;
  const p = S.floor.plan;
  $('plan-meta').textContent = p
    ? `${p.width_px} × ${p.height_px} px ${p.content_type.replace('image/', '').toUpperCase()}, ${p.transform ? `georeferenced (${p.kind}, RMS ${fmt(p.rms_error_m)} m)` : 'not georeferenced yet'}.`
    : 'No plan image.';
  $('georef-card').hidden = !(p && S.tool === 'georef');
  $('door-opts').hidden = S.tool !== 'door';
  $('hint').textContent = hintText();
  renderSelection();
  renderProblems();
  renderGeoref();
}

function hintText() {
  if (S.georef.pick >= 0) return `Click the floor position of point ${S.georef.pick + 1} (snaps to wall corners). Esc cancels.`;
  switch (S.tool) {
    case 'wall': return 'Click the start, then the end of each wall; walls chain until Esc or right-click. Shift keeps it at 0° or 90°. Ends snap to corners.';
    case 'door': return 'Click a wall where the door is: a gap of the given width is cut, centred there.';
    case 'zone': return 'Click the corners; click the first corner or press Enter to close the zone. Backspace removes the last corner.';
    case 'georef': return S.planImg
      ? (S.mode === 'image' ? 'Click recognisable points on the plan (corners, columns). Drag to move one; Delete removes the selected one.' : 'Preview of the plan placed with the current fit.')
      : 'Upload a plan image first.';
    default: return 'Click a wall or zone to select it; drag ends and corners. Double-click a zone edge to add a corner. Delete removes the selection. Wheel zooms, drag pans.';
  }
}

function renderSelection() {
  const card = $('sel-card'), body = $('sel-body'), sel = S.sel;
  if (!sel || (sel.type === 'wall' && !S.geom.walls[sel.i]) || (sel.type === 'zone' && !S.geom.zones[sel.i])) {
    card.hidden = true; S.sel = null;
    return;
  }
  card.hidden = false;
  if (sel.type === 'wall') {
    const w = S.geom.walls[sel.i];
    $('sel-title').textContent = `Wall ${sel.i + 1}`;
    body.innerHTML = `<div class="grid2">
      <label>From x <input type="number" step="0.01" data-f="0" value="${w[0]}"></label><label>y <input type="number" step="0.01" data-f="1" value="${w[1]}"></label>
      <label>To x <input type="number" step="0.01" data-f="2" value="${w[2]}"></label><label>y <input type="number" step="0.01" data-f="3" value="${w[3]}"></label></div>
      <div class="kv"><span>Length</span><b>${fmt(Math.hypot(w[2] - w[0], w[3] - w[1]))} m</b></div>
      <div class="row"><button id="sel-del">Delete wall</button></div>`;
    for (const inp of body.querySelectorAll('input')) {
      inp.oninput = () => { const v = Number(inp.value); if (Number.isFinite(v)) { w[Number(inp.dataset.f)] = v; S.dirty = true; $('save').disabled = false; draw(); } };
      inp.onchange = () => markDirty(false);
    }
  } else {
    const z = S.geom.zones[sel.i];
    $('sel-title').textContent = `Zone ${sel.i + 1}`;
    body.innerHTML = `<label class="stack">Name <input data-f="name" value="${esc(z.name)}" maxlength="200"></label>
      <label class="stack">Id <input data-f="id" value="${esc(z.id)}" pattern="[a-z0-9-]{1,64}" title="lowercase letters, digits and hyphens"></label>
      <div class="grid2"><label>Kind <select data-f="kind">${KINDS.map((k) => `<option ${k === z.kind ? 'selected' : ''}>${k}</option>`).join('')}</select></label>
      <label>Capacity <input type="number" min="0" max="100000" step="1" data-f="capacity" value="${z.capacity}"></label></div>
      <div class="kv"><span>Corners</span><b>${z.polygon.length}</b></div>
      <div class="kv"><span>Area</span><b>${fmt(ringArea(z.polygon), 1)} m²</b></div>
      <p class="muted">Changing the id starts a new zone: its history stays with the old id.</p>
      <div class="row"><button id="sel-del">Delete zone</button></div>`;
    for (const inp of body.querySelectorAll('[data-f]')) {
      inp.oninput = () => {
        const f = inp.dataset.f;
        z[f] = f === 'capacity' ? Math.round(Number(inp.value) || 0) : inp.value;
        S.dirty = true; $('save').disabled = false; $('version').textContent = `${S.geom.version} (unsaved changes)`;
        draw();
      };
    }
  }
  $('sel-del').onclick = deleteSelection;
}

function renderProblems() {
  const ps = S.problems;
  $('problems-card').hidden = !ps.length;
  $('problems').innerHTML = ps.map((p, n) => {
    const what = p.item === 'wall' ? `Wall ${p.index + 1}` : p.item === 'zone' ? `Zone ${p.index + 1}${S.geom.zones[p.index] ? ` (${esc(S.geom.zones[p.index].name)})` : ''}` : 'Floor';
    return `<li data-n="${n}"><span style="color:${CRIT.color}" aria-hidden="true">${CRIT.icon}</span> <b>${what}</b>: ${esc(p.message)}</li>`;
  }).join('');
  for (const li of $('problems').querySelectorAll('li')) {
    li.onclick = () => {
      const p = ps[Number(li.dataset.n)];
      if (p.item === 'wall' || p.item === 'zone') { S.sel = { type: p.item, i: p.index }; setTool('select'); }
    };
  }
}

function renderGeoref() {
  const g = S.georef, fit = g.fit;
  const worst = worstPoint(fit);
  const err = new Map();
  if (fit) fit.idx.forEach((i, k) => err.set(i, fit.errors_m[k]));
  $('georef-points').innerHTML = g.points.map((p, i) => `<tr class="${i === g.sel ? 'sel' : ''}" data-row="${i}">
    <td>${i + 1}</td><td>${Math.round(p.source.x)}, ${Math.round(p.source.y)}</td>
    <td class="xy"><input type="number" step="0.01" data-i="${i}" data-c="x" value="${p.floor ? p.floor.x : ''}" aria-label="Point ${i + 1} floor x">
      <input type="number" step="0.01" data-i="${i}" data-c="y" value="${p.floor ? p.floor.y : ''}" aria-label="Point ${i + 1} floor y"></td>
    <td>${err.has(i) ? `${fmt(err.get(i))} m` : '–'}${i === worst ? ` <span class="flag" title="Leaving this point out fits the others best"><span style="color:${WARN.color}" aria-hidden="true">${WARN.icon}</span> worst</span>` : ''}</td>
    <td><button class="link" data-pick="${i}" title="Click its position on the floor">Pick</button><button class="link" data-del="${i}" aria-label="Remove point ${i + 1}">✕</button></td></tr>`).join('');
  for (const inp of $('georef-points').querySelectorAll('input')) {
    inp.onchange = () => {
      const p = g.points[Number(inp.dataset.i)];
      const row = $('georef-points').querySelectorAll(`input[data-i="${inp.dataset.i}"]`);
      const x = parseFloat(row[0].value), y = parseFloat(row[1].value);
      p.floor = Number.isFinite(x) && Number.isFinite(y) ? { x, y } : null;
      scheduleFit();
    };
  }
  for (const b of $('georef-points').querySelectorAll('[data-pick]')) {
    b.onclick = () => { g.pick = Number(b.dataset.pick); S.mode = viewMode(); $('hint').textContent = hintText(); draw(); };
  }
  for (const b of $('georef-points').querySelectorAll('[data-del]')) b.onclick = () => removePoint(Number(b.dataset.del));
  for (const tr of $('georef-points').querySelectorAll('tr')) {
    tr.onclick = (e) => { if (e.target.closest('input, button')) return; g.sel = Number(tr.dataset.row); renderGeoref(); draw(); };
  }
  $('georef-rms').textContent = fit ? `${fmt(fit.rms_error_m)} m` : '–';
  $('georef-msg').textContent = g.err || (worst >= 0 ? `Point ${worst + 1} fits worst: check it, or remove it if it was mis-clicked.` : '');
  $('georef-save').disabled = !fit;
}

// ---------- drawing ----------
function geomPolys(g) {
  if (!g) return [];
  if (g.type === 'Polygon') return [g.coordinates];
  if (g.type === 'MultiPolygon') return g.coordinates;
  if (g.type === 'GeometryCollection') return g.geometries.flatMap(geomPolys);
  return [];
}
function tracePolys(ctx, g, v) {
  ctx.beginPath();
  for (const poly of geomPolys(g)) for (const ring of poly) {
    ring.forEach(([x, y], i) => (i ? ctx.lineTo(v.X(x), v.Y(y)) : ctx.moveTo(v.X(x), v.Y(y))));
    ctx.closePath();
  }
}
function handle(ctx, x, y, on) {
  ctx.beginPath();
  ctx.rect(x - 4, y - 4, 8, 8);
  ctx.fillStyle = on ? SEL : '#fff'; ctx.fill();
  ctx.strokeStyle = SEL; ctx.lineWidth = 1.5; ctx.stroke();
}
function marker(ctx, x, y, n, on) {
  ctx.beginPath();
  ctx.arc(x, y, 9, 0, 2 * Math.PI);
  ctx.fillStyle = on ? SEL : ACCENT; ctx.fill();
  ctx.strokeStyle = '#fff'; ctx.lineWidth = 2; ctx.stroke();
  ctx.fillStyle = '#fff'; ctx.font = '600 11px system-ui, sans-serif'; ctx.textAlign = 'center'; ctx.textBaseline = 'middle';
  ctx.fillText(String(n), x, y + 0.5);
}

function draw() {
  if (!S.geom) return;
  const c = $('map');
  const r = c.getBoundingClientRect();
  const dpr = window.devicePixelRatio || 1;
  c.width = Math.round(r.width * dpr);
  c.height = Math.round(r.height * dpr);
  const ctx = c.getContext('2d');
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  ctx.clearRect(0, 0, r.width, r.height);
  S.mode = viewMode();
  const v = S.view = makeView(r.width, r.height);
  if (S.mode === 'image') drawImageView(ctx, v);
  else drawFloorView(ctx, v);
}

function drawImageView(ctx, v) {
  ctx.imageSmoothingEnabled = v.s < 1;
  ctx.drawImage(S.planImg, v.X(0), v.Y(0), S.planImg.width * v.s, S.planImg.height * v.s);
  ctx.strokeStyle = '#999'; ctx.lineWidth = 1;
  ctx.strokeRect(v.X(0), v.Y(0), S.planImg.width * v.s, S.planImg.height * v.s);
  S.georef.points.forEach((p, i) => marker(ctx, v.X(p.source.x), v.Y(p.source.y), i + 1, i === S.georef.sel));
}

function drawFloorView(ctx, v) {
  const g = S.geom, grid = g.grid, f = S.floor;
  // floor bounds
  ctx.fillStyle = '#fafafa';
  ctx.fillRect(v.X(grid.origin_x), v.Y(grid.origin_y + grid.height_m), grid.width_m * v.s, grid.height_m * v.s);
  ctx.strokeStyle = '#c8c8c8'; ctx.lineWidth = 1; ctx.setLineDash([6, 4]);
  ctx.strokeRect(v.X(grid.origin_x), v.Y(grid.origin_y + grid.height_m), grid.width_m * v.s, grid.height_m * v.s);
  ctx.setLineDash([]);

  // plan image: the preview fit while georeferencing, otherwise the stored transform
  const preview = S.tool === 'georef' && $('georef-preview').checked && S.georef.fit;
  const t = preview ? S.georef.fit.transform : f.plan?.transform;
  if (S.planImg && t && $('show-plan').checked) {
    ctx.save();
    ctx.globalAlpha = preview ? 0.6 : 0.4;
    const s = v.s;
    ctx.transform(s * t[0], -s * t[3], s * t[1], -s * t[4], v.X(0) + s * t[2], v.Y(0) - s * t[5]);
    ctx.drawImage(S.planImg, 0, 0);
    ctx.restore();
  }

  // camera views (as last saved)
  if ($('show-fov').checked) {
    for (const cam of f.cameras) {
      tracePolys(ctx, cam.fov, v);
      ctx.fillStyle = 'rgba(120,120,120,0.08)'; ctx.fill('evenodd');
      ctx.strokeStyle = 'rgba(90,90,90,0.6)'; ctx.lineWidth = 1; ctx.setLineDash([4, 3]); ctx.stroke(); ctx.setLineDash([]);
    }
  }

  const bad = { wall: new Set(), zone: new Set() };
  for (const p of S.problems) if (bad[p.item]) bad[p.item].add(p.index);

  // zones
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

  // walls
  ctx.lineCap = 'round';
  g.walls.forEach((w, i) => {
    const on = S.sel?.type === 'wall' && S.sel.i === i;
    ctx.beginPath();
    ctx.moveTo(v.X(w[0]), v.Y(w[1])); ctx.lineTo(v.X(w[2]), v.Y(w[3]));
    ctx.strokeStyle = bad.wall.has(i) ? BAD : on ? SEL : '#2b2b2b';
    ctx.lineWidth = on ? 4 : 2.5;
    if (bad.wall.has(i)) ctx.setLineDash([6, 4]);
    ctx.stroke();
    ctx.setLineDash([]);
  });
  // endpoints, where snapping goes, while drawing
  if (S.tool === 'wall' || S.tool === 'zone' || S.georef.pick >= 0) {
    ctx.fillStyle = '#2b2b2b';
    for (const w of g.walls) for (const e of [0, 1]) { ctx.beginPath(); ctx.arc(v.X(w[2 * e]), v.Y(w[2 * e + 1]), 2.2, 0, 2 * Math.PI); ctx.fill(); }
  }

  // cameras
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

  // zone labels (text ink)
  ctx.font = '600 12px system-ui, sans-serif'; ctx.textAlign = 'center'; ctx.textBaseline = 'middle';
  for (const z of g.zones) {
    if (z.polygon.length < 3) continue;
    const [cx, cy] = ringCentroid(z.polygon);
    ctx.lineWidth = 3; ctx.strokeStyle = 'rgba(255,255,255,0.85)'; ctx.strokeText(z.name, v.X(cx), v.Y(cy));
    ctx.fillStyle = '#191919'; ctx.fillText(z.name, v.X(cx), v.Y(cy));
  }

  // selection handles
  if (S.sel?.type === 'wall') {
    const w = g.walls[S.sel.i];
    if (w) { handle(ctx, v.X(w[0]), v.Y(w[1])); handle(ctx, v.X(w[2]), v.Y(w[3])); }
  } else if (S.sel?.type === 'zone') {
    const z = g.zones[S.sel.i];
    if (z) z.polygon.forEach(([x, y], k) => handle(ctx, v.X(x), v.Y(y), S.drag?.type === 'vert' && S.drag.k === k));
  }

  // georeference floor points
  if (S.tool === 'georef') {
    S.georef.points.forEach((p, i) => { if (p.floor) marker(ctx, v.X(p.floor.x), v.Y(p.floor.y), i + 1, i === S.georef.sel || i === S.georef.pick); });
  }

  drawDraft(ctx, v);
}

function drawDraft(ctx, v) {
  if (!S.cursor || S.drag) return;
  const [px, py] = S.cursor;
  if (S.tool === 'door') {
    const h = hitWall(px, py);
    const width = Number($('door-w').value);
    if (h && width > 0) {
      const w = S.geom.walls[h.i], L = Math.hypot(w[2] - w[0], w[3] - w[1]);
      const at = (d) => [w[0] + ((w[2] - w[0]) * d) / L, w[1] + ((w[3] - w[1]) * d) / L];
      const a = at(Math.max(0, h.t * L - width / 2)), b = at(Math.min(L, h.t * L + width / 2));
      ctx.strokeStyle = '#fff'; ctx.lineWidth = 5;
      ctx.beginPath(); ctx.moveTo(v.X(a[0]), v.Y(a[1])); ctx.lineTo(v.X(b[0]), v.Y(b[1])); ctx.stroke();
      ctx.strokeStyle = SEL; ctx.lineWidth = 1.5; ctx.setLineDash([3, 3]); ctx.stroke(); ctx.setLineDash([]);
    }
    return;
  }
  const anchor = S.tool === 'wall' ? S.draft?.a : S.tool === 'zone' ? S.draft?.pts.at(-1) : null;
  if (S.tool !== 'wall' && S.tool !== 'zone' && S.georef.pick < 0) return;
  const { p, snapped } = snap(px, py, anchor);
  if (snapped) {
    ctx.beginPath(); ctx.arc(v.X(p[0]), v.Y(p[1]), 6, 0, 2 * Math.PI);
    ctx.strokeStyle = ACCENT; ctx.lineWidth = 2; ctx.stroke();
  }
  ctx.strokeStyle = ACCENT; ctx.lineWidth = 2; ctx.setLineDash([5, 4]);
  if (S.tool === 'wall' && S.draft) {
    const a = S.draft.a;
    ctx.beginPath(); ctx.moveTo(v.X(a[0]), v.Y(a[1])); ctx.lineTo(v.X(p[0]), v.Y(p[1])); ctx.stroke();
    label(ctx, `${fmt(Math.hypot(p[0] - a[0], p[1] - a[1]))} m`, (v.X(a[0]) + v.X(p[0])) / 2, (v.Y(a[1]) + v.Y(p[1])) / 2 - 10);
  } else if (S.tool === 'zone' && S.draft?.pts.length) {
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

function label(ctx, text, x, y) {
  ctx.font = '12px system-ui, sans-serif'; ctx.textAlign = 'center'; ctx.textBaseline = 'middle';
  const w = ctx.measureText(text).width + 8;
  ctx.fillStyle = 'rgba(255,255,255,0.9)'; ctx.fillRect(x - w / 2, y - 9, w, 18);
  ctx.fillStyle = '#191919'; ctx.fillText(text, x, y);
}

init();
