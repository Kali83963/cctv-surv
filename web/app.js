// Campus Vision prototype UI (SPEC-006). Vanilla JS + canvas, no build step (ADR-005).
'use strict';

const $ = (id) => document.getElementById(id);
// Sequential single-hue ramp (blue 100 → 700), light = low, dark = high.
const RAMP = ['#cce3fd', '#b6d5f8', '#9dc8f7', '#84b9f3', '#6aabf1', '#519ced', '#338ced',
  '#257de0', '#2370cd', '#1b64be', '#1757ac', '#0f4a96', '#0e3d7e'];
// Reserved status palette, always shown with icon + label (never colour alone).
const STATUS = {
  ok: { color: '#0aac23', icon: '●', label: 'OK' },
  busy: { color: '#fbb315', icon: '▲', label: 'Busy' },
  full: { color: '#dc3c3d', icon: '■', label: 'Full' },
};
// Camera stream health (REQ-009-5) reuses the reserved status hues, each with its own shape + label.
const CAM_STATUS = {
  online: { color: '#0aac23', icon: '●', shape: 'circle', label: 'Online' },
  connecting: { color: '#fbb315', icon: '▲', shape: 'triangle', label: 'Connecting' },
  offline: { color: '#dc3c3d', icon: '■', shape: 'square', label: 'Offline' },
};
const camStatus = (c) => (c.simulated ? null : CAM_STATUS[c.health?.status] || null);
// Recording status (SPEC-014 REQ-014-6): reserved status hues for states that need attention,
// neutral for the rest; always icon + label.
const REC_STATUS = {
  recording: { color: '#0aac23', icon: '●', label: 'Recording' },
  idle: { color: '#6b7280', icon: '○', label: 'Not recording (outside schedule)' },
  stalled: { color: '#fbb315', icon: '▲', label: 'Recording stalled' },
  error: { color: '#dc3c3d', icon: '■', label: 'Recording error' },
  off: { color: '#6b7280', icon: '○', label: 'Recording off' },
};
const recStatus = (c) => (c.simulated || !c.recording ? null : REC_STATUS[c.recording.status] || null);
// Detection quality (SPEC-015 REQ-015-9): sequential, one hue (violet; blue is the heatmap's),
// darker = a taller person in the image. Status hues are reserved, so none is used here.
const QUALITY = {
  good: { color: '#4b2fa8', label: 'Good' },
  fair: { color: '#9580dc', label: 'Fair' },
  poor: { color: '#d6ccf4', label: 'Poor' },
};
const HEALTH_REFRESH_MS = 5000;
const LIVE_ALPHA = 1 / 30; // 30-second exponential average for the live heatmap
const LIVE_MAX = 1;        // live scale: 0..1 person per cell

const state = {
  floor: null, coverage: null, mode: 'live', es: null,
  heat: new Map(), heatMax: LIVE_MAX, heatTitle: '', heatUnit: '',
  zoneRows: [], view: null, cells: null, healthTimer: null,
  quality: null, qualityCells: null, // REQ-015-7: loaded when the layer is first shown
  plan: null, // REQ-016-11: the floor's georeferenced plan image, once loaded
};

async function api(path) {
  const r = await CV.fetch(path); // signs in again on 401 (REQ-013-9)
  if (!r.ok) {
    const body = await r.json().catch(() => ({}));
    throw new Error(body.error || `${r.status} ${r.statusText}`);
  }
  return r.json();
}
const status = (msg) => { $('status').textContent = msg || ''; };
const fmt = (v, d = 1) => (v == null || isNaN(v) ? '–' : Number(v).toFixed(d));
const rampColor = (t) => RAMP[Math.round(Math.max(0, Math.min(1, t)) * (RAMP.length - 1))];
const zoneState = (pct) => (pct > 90 ? STATUS.full : pct >= 70 ? STATUS.busy : STATUS.ok);

// ---------- bootstrap ----------
async function init() {
  wireControls();
  try { await CV.whoami($('user')); } catch (e) { status(e.message); return; }
  if (!CV.can('live:read')) { // REQ-013-9: the live stream needs the operator role
    $('mode-live').hidden = true;
    state.mode = 'hist';
    $('mode-hist').classList.add('on');
    $('mode-hist').setAttribute('aria-selected', true);
    $('hist-controls').hidden = false;
    $('chart-card').hidden = false;
    setPreset(60);
  }
  let sites;
  try { sites = await api('/v1/sites'); } catch (e) { status(`API error: ${e.message}`); return; }
  const sel = $('floor');
  sel.innerHTML = '';
  for (const s of sites) for (const b of s.buildings) for (const f of b.floors) {
    sel.add(new Option(`${s.name} › ${b.name} › ${f.name}`, f.id));
  }
  if (!sel.options.length) {
    status(CV.me.scope.includes('*') ? 'No floors yet. Run: go run ./tools/seed'
      : CV.me.scope.length ? `No floors in your assigned sites or buildings (${CV.me.scope.join(', ')}).`
        : 'Your account has no sites or buildings assigned (cv_scope).');
    return;
  }
  const want = new URLSearchParams(location.search).get('floor'); // e.g. back from the floor editor
  if (want && [...sel.options].some((o) => o.value === want)) sel.value = want;
  await loadFloor(sel.value);
}

async function loadFloor(id) {
  try {
    [state.floor, state.coverage] = await Promise.all([api(`/v1/floors/${id}`), api(`/v1/floors/${id}/coverage`)]);
  } catch (e) { status(`Could not load floor: ${e.message}`); return; }
  state.heat = new Map();
  state.quality = null; state.qualityCells = null;
  loadPlan();
  $('edit-floor').hidden = !CV.can('config:write'); // REQ-016-10; the gateway checks too
  $('edit-floor').href = `floor.html?floor=${encodeURIComponent(id)}`;
  if ($('l-quality').checked) loadQuality();
  state.zoneRows = state.floor.zones.map((z) => ({ zone_id: z.zone_id || z.id, name: z.name, count: null, capacity: z.capacity }));
  state.cells = null;
  renderCoverage(); renderCams(); renderZones();
  if (state.mode === 'live') startLive(); else { await loadJobs(); await loadHistory(); }
  draw();
  clearInterval(state.healthTimer);
  state.healthTimer = setInterval(refreshHealth, HEALTH_REFRESH_MS);
}

// loadPlan loads the floor's plan image when it has been georeferenced. REQ-016-11
function loadPlan() {
  const f = state.floor, p = f.plan;
  state.plan = null;
  $('l-plan-wrap').hidden = !(p && p.transform);
  if (!p || !p.transform) return;
  const img = new Image();
  img.onload = () => { if (state.floor === f) { state.plan = img; draw(); } };
  img.src = `/v1/floors/${encodeURIComponent(f.id)}/plan/image?v=${encodeURIComponent(p.updated_at)}`;
}

// Refresh camera stream health only; geometry does not change while a floor is shown. REQ-009-5
async function refreshHealth() {
  const f = state.floor;
  if (!f || document.hidden || !f.cameras.some((c) => !c.simulated)) return;
  let fresh;
  try { fresh = await api(`/v1/floors/${f.id}`); } catch { return; }
  if (state.floor !== f) return; // floor changed while fetching
  const byId = new Map(fresh.cameras.map((c) => [c.id, c]));
  for (const c of f.cameras) {
    c.health = byId.get(c.id)?.health;
    c.recording = byId.get(c.id)?.recording;
  }
  renderCams(); draw();
}

function wireControls() {
  $('floor').onchange = (e) => loadFloor(e.target.value);
  $('mode-live').onclick = () => setMode('live');
  $('mode-hist').onclick = () => setMode('hist');
  for (const id of ['l-fov', 'l-blind', 'l-zones', 'l-plan']) $(id).onchange = draw;
  // The heatmap and detection quality both fill cells: one at a time.
  $('l-heat').onchange = () => { if ($('l-heat').checked) $('l-quality').checked = false; draw(); };
  $('l-quality').onchange = () => {
    if ($('l-quality').checked) { $('l-heat').checked = false; if (!state.quality) loadQuality(); }
    draw();
  };
  for (const b of $('presets').querySelectorAll('button')) {
    b.onclick = () => { setPreset(Number(b.dataset.min)); $('job').value = ''; loadHistory(); };
  }
  $('job').onchange = () => {
    const opt = $('job').selectedOptions[0];
    if (opt && opt.dataset.from) {
      $('from').value = toLocalInput(new Date(opt.dataset.from));
      $('to').value = toLocalInput(new Date(opt.dataset.to));
      markPreset(null);
    }
  };
  $('load').onclick = loadHistory;
  window.addEventListener('resize', draw);
  const c = $('map');
  c.addEventListener('mousemove', onHover);
  c.addEventListener('mouseleave', () => { $('tip').hidden = true; });
}

function setMode(mode) {
  state.mode = mode;
  $('mode-live').classList.toggle('on', mode === 'live');
  $('mode-hist').classList.toggle('on', mode === 'hist');
  $('mode-live').setAttribute('aria-selected', mode === 'live');
  $('mode-hist').setAttribute('aria-selected', mode === 'hist');
  $('hist-controls').hidden = mode !== 'hist';
  $('chart-card').hidden = mode !== 'hist';
  if (mode === 'live') { startLive(); return; }
  stopLive();
  if (!$('from').value) setPreset(60);
  loadJobs().then(loadHistory);
}

// ---------- live (REQ-006-4) ----------
function stopLive() { if (state.es) { state.es.close(); state.es = null; } }

function startLive() {
  stopLive();
  state.heat = new Map();
  state.heatMax = LIVE_MAX;
  state.heatTitle = `People per ${state.floor.cell_m} m cell (30 s average)`;
  state.heatUnit = 'people';
  $('total-title').textContent = 'People on floor now';
  $('total').textContent = '–';
  $('total-sub').textContent = '';
  status('Waiting for live data… (is vision-worker running?)');
  const es = new EventSource(`/v1/floors/${state.floor.id}/live`);
  es.onmessage = (e) => onLive(JSON.parse(e.data));
  es.onerror = () => {
    status('Live stream interrupted, reconnecting…');
    // A refused reconnect closes the stream for good: sign in again if the session has ended.
    if (es.readyState === EventSource.CLOSED && state.es === es) {
      CV.fetch('/v1/me').then(() => setTimeout(() => { if (state.es === es) startLive(); }, 3000)).catch(() => {});
    }
  };
  state.es = es;
}

function onLive(f) {
  const next = new Map();
  for (const [k, v] of state.heat) next.set(k, v * (1 - LIVE_ALPHA));
  for (const [ix, iy, c] of f.cells) {
    const k = `${ix},${iy}`;
    next.set(k, (next.get(k) || 0) + LIVE_ALPHA * c);
  }
  for (const [k, v] of next) if (v < 0.003) next.delete(k);
  state.heat = next;
  state.zoneRows = f.zones.map((z) => ({ ...z }));
  $('total').textContent = f.total;
  $('total-sub').textContent = `in camera coverage · updated ${new Date(f.ts_ms).toLocaleTimeString()}`;
  status('Live');
  renderZones();
  draw();
}

// ---------- history (REQ-006-5) ----------
function toLocalInput(d) {
  const p = (n) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`;
}
function markPreset(min) {
  for (const b of $('presets').querySelectorAll('button')) b.classList.toggle('on', Number(b.dataset.min) === min);
}
function setPreset(min) {
  const to = new Date();
  $('to').value = toLocalInput(new Date(to.getTime() + 60000));
  $('from').value = toLocalInput(new Date(to.getTime() - min * 60000));
  markPreset(min);
}
function pickStep(ms) {
  const raw = ms / 1000 / 150;
  return [1, 5, 10, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200, 21600, 86400].find((s) => s >= raw) || 86400;
}

async function loadJobs() {
  const sel = $('job');
  const keep = sel.value;
  sel.length = 1;
  try {
    const jobs = await api('/v1/jobs');
    for (const j of jobs.filter((j) => j.floor_id === state.floor.id)) {
      const label = `Replay ${new Date(j.from).toLocaleString()} → ${new Date(j.to).toLocaleTimeString()} (${j.status}${j.status === 'running' ? ' ' + Math.round(j.progress * 100) + '%' : ''})`;
      const o = new Option(label, j.id);
      o.dataset.from = j.from; o.dataset.to = j.to;
      sel.add(o);
    }
    sel.value = keep;
  } catch (e) { status(`Jobs: ${e.message}`); }
}

async function loadHistory() {
  if (!state.floor) return;
  const from = new Date($('from').value), to = new Date($('to').value);
  if (!(to > from)) { status('“To” must be after “From”.'); return; }
  const job = $('job').value, metric = $('metric').value;
  const q = `from=${from.toISOString()}&to=${to.toISOString()}&job=${encodeURIComponent(job)}`;
  status('Loading…');
  try {
    const [hm, ts] = await Promise.all([
      api(`/v1/floors/${state.floor.id}/heatmap?${q}&metric=${metric}`),
      api(`/v1/floors/${state.floor.id}/timeseries?${q}&step=${pickStep(to - from)}`),
    ]);
    state.heat = new Map(hm.cells.map((c) => [`${c.ix},${c.iy}`, c.value]));
    const vals = hm.cells.map((c) => c.value).sort((a, b) => a - b);
    state.heatMax = vals.length ? Math.max(vals[Math.floor((vals.length - 1) * 0.98)], 1e-6) : 1;
    state.heatTitle = metric === 'dwell' ? 'Person-seconds per cell' : `Mean people per ${state.floor.cell_m} m cell`;
    state.heatUnit = metric === 'dwell' ? 'person-s' : 'people';

    const totals = ts.total.map((p) => p.value);
    const mean = totals.length ? totals.reduce((a, b) => a + b, 0) / totals.length : null;
    const peak = ts.total.reduce((m, p) => (!m || p.value > m.value ? p : m), null);
    $('total-title').textContent = 'Average people on floor';
    $('total').textContent = mean == null ? '–' : fmt(mean);
    $('total-sub').textContent = peak ? `peak ${fmt(peak.value)} at ${new Date(peak.t).toLocaleString()}` : 'no data in range';
    state.zoneRows = state.floor.zones.map((z) => {
      const s = ts.zones[z.id] || [];
      const avg = s.length ? s.reduce((a, p) => a + p.value, 0) / s.length : null;
      return { zone_id: z.id, name: z.name, count: avg, capacity: z.capacity, avg: true };
    });
    renderZones();
    renderChart(ts);
    status(`${hm.frames.toLocaleString()} seconds of data · ${hm.tier} tier${job ? ' · ' + job : ''}`);
  } catch (e) { status(`History: ${e.message}`); }
  draw();
}

// ---------- side panels ----------
function renderZones() {
  const ul = $('zones');
  ul.innerHTML = '';
  for (const z of state.zoneRows) {
    const li = document.createElement('li');
    const pct = z.count != null && z.capacity ? (100 * z.count) / z.capacity : null;
    const st = pct == null ? null : zoneState(pct);
    const countTxt = z.count == null ? '–' : z.avg ? `avg ${fmt(z.count)}` : z.count;
    li.innerHTML = `<div class="zrow"><span>${escapeHTML(z.name)}</span>
      <span>${countTxt} / ${z.capacity}
      ${st ? `<span class="state"><b style="color:${st.color}">${st.icon}</b>${st.label}</span>` : ''}</span></div>
      <div class="zbar"><i style="width:${Math.min(100, pct || 0)}%;background:${st ? st.color : '#ccc'}"></i></div>`;
    ul.appendChild(li);
  }
}

// loadQuality fetches the detection-quality layer of the shown floor. REQ-015-7
async function loadQuality() {
  const f = state.floor;
  let q;
  try { q = await api(`/v1/floors/${f.id}/quality`); } catch (e) { status(`Could not load detection quality: ${e.message}`); return; }
  if (state.floor !== f) return;
  state.quality = q;
  state.qualityCells = new Map(q.cells.map(([ix, iy, cam, px, band]) => [`${ix},${iy}`, { cam, px, band }]));
  $('quality-legend').title = `Height of a standing person at the detector's ${q.detector_input_px} px input`;
  draw();
}

function renderCoverage() {
  const c = state.coverage;
  $('cov-pct').textContent = `${fmt(c.coverage_pct)} %`;
  $('cov-overlap').textContent = `${fmt(c.overlap_area_m2, 0)} m²`;
  $('cov-zones').innerHTML = c.zones.map((z) => `<li><span>${escapeHTML(z.name)}</span><span>${fmt(z.coverage_pct, 0)} %</span></li>`).join('');
  // REQ-015-9: the walkable area by detection quality, as a bar with a labelled row per band.
  const qa = c.quality_area_m2;
  if (qa && c.walkable_area_m2 > 0) {
    const pct = (a) => (100 * a) / c.walkable_area_m2;
    const bands = ['good', 'fair', 'poor'];
    $('cov-quality').innerHTML = `<div class="kv"><span>Detection quality (share of walkable area)</span></div>
      <div class="qbar" role="img" aria-label="${bands.map((b) => `${QUALITY[b].label} ${fmt(pct(qa[b]), 0)} %`).join(', ')}">
        ${bands.map((b) => `<i style="width:${pct(qa[b])}%;background:${QUALITY[b].color}"></i>`).join('')}</div>
      ${bands.map((b) => `<div class="kv"><span><i class="sw q-${b}"></i> ${QUALITY[b].label}</span><b>${fmt(pct(qa[b]), 0)} %</b></div>`).join('')}`;
  } else $('cov-quality').innerHTML = '';
  // REQ-015-8/9: where a camera's range is longer than the distance it detects people at. The
  // suggestion is rounded down to 0.5 m, so under 1 m shorter is rounding, not worth listing.
  const names = new Map(state.floor.cameras.map((cam) => [cam.id, cam.name]));
  const short = (c.cameras || []).filter((r) => r.suggested_max_range_m != null && r.suggested_max_range_m <= r.max_range_m - 1);
  $('cov-ranges').innerHTML = short.length ? `<li class="muted"><span>Detects people only up to</span></li>` + short.map((r) =>
    `<li><span>${escapeHTML(names.get(r.camera_id) || r.camera_id)}</span><span>${fmt(r.suggested_max_range_m, 1)} m of ${fmt(r.max_range_m, 0)} m</span></li>`).join('') : '';
}

function renderCams() {
  $('cams').innerHTML = state.floor.cameras.map((c) => {
    const st = camStatus(c);
    const h = c.health;
    let what = 'simulated';
    if (!c.simulated) {
      what = st ? `<span class="sdot" style="color:${st.color}" aria-hidden="true">${st.icon}</span> ${st.label}` : 'no stream report';
      if (h && h.status === 'online') what += ` · ${fmt(h.fps, 0)} fps · ${h.width}×${h.height} ${escapeHTML(h.codec)}`;
      const rs = recStatus(c);
      if (rs) what += `<br><span class="sdot" style="color:${rs.color}" aria-hidden="true">${rs.icon}</span> ${rs.label}`;
    }
    const cal = CV.can('config:write') // REQ-013-9
      ? `<a href="calibrate.html?camera=${encodeURIComponent(c.id)}" title="Open in the calibration studio">Calibrate</a>` : '';
    return `<li><span>${escapeHTML(c.name)}${cal}</span>
    <span class="muted">${what}${c.calibration_error_m != null ? ` · ±${fmt(c.calibration_error_m, 2)} m` : ''}</span></li>`;
  }).join('');
}

function escapeHTML(s) {
  return String(s).replace(/[&<>"']/g, (ch) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[ch]));
}

// ---------- line chart: single series, crosshair readout, table view ----------
function renderChart(ts) {
  const box = $('chart');
  const pts = ts.total;
  if (!pts.length) { box.innerHTML = '<p class="muted">No data in this range.</p>'; $('chart-table').innerHTML = ''; return; }
  const W = box.clientWidth || 300, H = 160, m = { l: 34, r: 8, t: 22, b: 20 };
  const t0 = new Date(pts[0].t).getTime(), t1 = new Date(pts[pts.length - 1].t).getTime() || t0 + 1;
  const vmax = niceMax(Math.max(...pts.map((p) => p.value), 1));
  const x = (t) => m.l + ((t - t0) / Math.max(1, t1 - t0)) * (W - m.l - m.r);
  const y = (v) => H - m.b - (v / vmax) * (H - m.t - m.b);
  const d = pts.map((p, i) => `${i ? 'L' : 'M'}${x(new Date(p.t).getTime()).toFixed(1)},${y(p.value).toFixed(1)}`).join('');
  const grid = [0, 0.5, 1].map((f) => `<line class="axis" x1="${m.l}" x2="${W - m.r}" y1="${y(vmax * f)}" y2="${y(vmax * f)}"/>
    <text x="${m.l - 4}" y="${y(vmax * f) + 3}" text-anchor="end">${fmt(vmax * f, 0)}</text>`).join('');
  const tl = (t) => new Date(t).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  box.innerHTML = `<svg viewBox="0 0 ${W} ${H}" role="img" aria-label="Average people on floor over time">
    ${grid}
    <text x="${m.l}" y="${H - 4}">${tl(t0)}</text><text x="${W - m.r}" y="${H - 4}" text-anchor="end">${tl(t1)}</text>
    <path d="${d}" fill="none" stroke="#257de0" stroke-width="2" stroke-linejoin="round" stroke-linecap="round"/>
    <line id="xh" class="axis" y1="${m.t}" y2="${H - m.b}" visibility="hidden"/>
    <circle id="xdot" r="4" fill="#257de0" stroke="#fff" stroke-width="2" visibility="hidden"/>
    <text id="xread" x="${m.l}" y="12" style="fill:#191919;font-size:11px"></text>
    <rect x="${m.l}" y="0" width="${W - m.l - m.r}" height="${H}" fill="transparent" id="xhit"/>
  </svg>`;
  const svg = box.querySelector('svg');
  svg.querySelector('#xhit').addEventListener('mousemove', (e) => {
    const r = svg.getBoundingClientRect();
    const px = ((e.clientX - r.left) / r.width) * W;
    let best = pts[0], bd = Infinity;
    for (const p of pts) { const dd = Math.abs(x(new Date(p.t).getTime()) - px); if (dd < bd) { bd = dd; best = p; } }
    const bx = x(new Date(best.t).getTime()), by = y(best.value);
    svg.querySelector('#xh').setAttribute('x1', bx); svg.querySelector('#xh').setAttribute('x2', bx);
    svg.querySelector('#xh').setAttribute('visibility', 'visible');
    const dot = svg.querySelector('#xdot');
    dot.setAttribute('cx', bx); dot.setAttribute('cy', by); dot.setAttribute('visibility', 'visible');
    svg.querySelector('#xread').textContent = `${new Date(best.t).toLocaleString()}: ${fmt(best.value)} people`;
  });
  svg.querySelector('#xhit').addEventListener('mouseleave', () => {
    for (const id of ['#xh', '#xdot']) svg.querySelector(id).setAttribute('visibility', 'hidden');
    svg.querySelector('#xread').textContent = '';
  });
  $('chart-table').innerHTML = `<table><tr><th>Time</th><th>Avg people</th></tr>${pts.map((p) =>
    `<tr><td>${new Date(p.t).toLocaleString()}</td><td>${fmt(p.value)}</td></tr>`).join('')}</table>`;
}

function niceMax(v) {
  const p = Math.pow(10, Math.floor(Math.log10(v)));
  return [1, 2, 2.5, 5, 10].map((k) => k * p).find((k) => k >= v);
}

// ---------- map canvas (REQ-006-1, -2, -6) ----------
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
function ringCentroid(ring) {
  let x = 0, y = 0;
  const n = ring.length - 1 || 1;
  for (let i = 0; i < n; i++) { x += ring[i][0]; y += ring[i][1]; }
  return [x / n, y / n];
}
function inRing(ring, x, y) {
  let inside = false;
  for (let i = 0, j = ring.length - 1; i < ring.length; j = i++) {
    const [xi, yi] = ring[i], [xj, yj] = ring[j];
    if ((yi > y) !== (yj > y) && x < ((xj - xi) * (y - yi)) / (yj - yi) + xi) inside = !inside;
  }
  return inside;
}
let hatchPattern = null;
function hatch(ctx) {
  if (hatchPattern) return hatchPattern;
  const p = document.createElement('canvas');
  p.width = p.height = 8;
  const g = p.getContext('2d');
  g.strokeStyle = 'rgba(80,80,80,.55)';
  g.lineWidth = 1;
  g.beginPath(); g.moveTo(0, 8); g.lineTo(8, 0); g.stroke();
  hatchPattern = ctx.createPattern(p, 'repeat');
  return hatchPattern;
}

function draw() {
  const f = state.floor;
  if (!f) return;
  const c = $('map');
  const r = c.getBoundingClientRect();
  const dpr = window.devicePixelRatio || 1;
  c.width = Math.round(r.width * dpr);
  c.height = Math.round(r.height * dpr);
  const ctx = c.getContext('2d');
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  hatchPattern = null;
  const W = r.width, H = r.height, pad = 28;
  const s = Math.min((W - 2 * pad) / f.width_m, (H - 2 * pad) / f.height_m);
  const ox = (W - f.width_m * s) / 2, oy = (H - f.height_m * s) / 2;
  const v = {
    s,
    X: (x) => ox + (x - f.origin_x) * s,
    Y: (y) => H - oy - (y - f.origin_y) * s, // y up
    inv: (px, py) => ({ x: (px - ox) / s + f.origin_x, y: (H - oy - py) / s + f.origin_y }),
  };
  state.view = v;
  ctx.clearRect(0, 0, W, H);

  // walkable area
  tracePolys(ctx, f.walkable, v);
  ctx.fillStyle = '#f4f4f4';
  ctx.fill('evenodd');

  // floor plan image (REQ-016-11): image pixels → floor metres (stored transform) → canvas
  if (state.plan && $('l-plan').checked) {
    const t = f.plan.transform;
    ctx.save();
    ctx.globalAlpha = 0.35;
    ctx.transform(s * t[0], -s * t[3], s * t[1], -s * t[4], ox + s * (t[2] - f.origin_x), H - oy - s * (t[5] - f.origin_y));
    ctx.drawImage(state.plan, 0, 0);
    ctx.restore();
  }

  // camera views (fill)
  if ($('l-fov').checked) {
    ctx.fillStyle = 'rgba(120,120,120,0.08)';
    for (const cam of f.cameras) { tracePolys(ctx, cam.fov, v); ctx.fill('evenodd'); }
  }
  // blind spots
  if ($('l-blind').checked && state.coverage) {
    tracePolys(ctx, state.coverage.blind_spots, v);
    ctx.fillStyle = hatch(ctx);
    ctx.fill('evenodd');
  }
  // detection quality cells (REQ-015-9)
  if ($('l-quality').checked && state.quality) {
    const g = state.quality.grid, size = g.cell_m * s;
    for (const [k, q] of state.qualityCells) {
      const [ix, iy] = k.split(',').map(Number);
      ctx.fillStyle = QUALITY[q.band].color;
      ctx.fillRect(v.X(g.origin_x + ix * g.cell_m), v.Y(g.origin_y + (iy + 1) * g.cell_m), size + 0.5, size + 0.5);
    }
  }
  // heatmap cells
  if ($('l-heat').checked) {
    const cell = f.cell_m, size = cell * s;
    for (const [k, val] of state.heat) {
      const t = val / state.heatMax;
      if (t < 0.02) continue;
      const [ix, iy] = k.split(',').map(Number);
      ctx.fillStyle = rampColor(t);
      ctx.fillRect(v.X(f.origin_x + ix * cell), v.Y(f.origin_y + (iy + 1) * cell), size + 0.5, size + 0.5);
    }
  }
  // zones
  if ($('l-zones').checked) {
    ctx.strokeStyle = '#b5b5b5';
    ctx.lineWidth = 1;
    ctx.setLineDash([]);
    for (const z of f.zones) { tracePolys(ctx, z.geometry, v); ctx.stroke(); }
  }
  // walls
  if (f.walls && f.walls.coordinates) {
    ctx.strokeStyle = '#2b2b2b';
    ctx.lineWidth = 2;
    ctx.lineCap = 'round';
    ctx.beginPath();
    for (const line of f.walls.coordinates) line.forEach(([x, y], i) => (i ? ctx.lineTo(v.X(x), v.Y(y)) : ctx.moveTo(v.X(x), v.Y(y))));
    ctx.stroke();
  }
  // camera views (outline) + cameras
  for (const cam of f.cameras) {
    if ($('l-fov').checked) {
      ctx.strokeStyle = 'rgba(90,90,90,0.6)';
      ctx.lineWidth = 1;
      ctx.setLineDash([4, 3]);
      tracePolys(ctx, cam.fov, v);
      ctx.stroke();
      ctx.setLineDash([]);
    }
    const px = v.X(cam.position.x), py = v.Y(cam.position.y);
    if (cam.pose) {
      const a = (cam.pose.yaw_deg * Math.PI) / 180;
      ctx.strokeStyle = '#191919'; ctx.lineWidth = 2;
      ctx.beginPath(); ctx.moveTo(px, py); ctx.lineTo(px + 14 * Math.cos(a), py - 14 * Math.sin(a)); ctx.stroke();
    }
    const st = camStatus(cam);
    ctx.beginPath();
    if (st?.shape === 'triangle') { ctx.moveTo(px, py - 7); ctx.lineTo(px + 6.5, py + 5); ctx.lineTo(px - 6.5, py + 5); ctx.closePath(); }
    else if (st?.shape === 'square') ctx.rect(px - 5.5, py - 5.5, 11, 11);
    else ctx.arc(px, py, st ? 6 : 5, 0, 2 * Math.PI);
    ctx.fillStyle = st ? st.color : '#191919'; ctx.fill();
    ctx.strokeStyle = '#fff'; ctx.lineWidth = 2; ctx.stroke();
  }
  // zone labels (text ink, never series colour)
  if ($('l-zones').checked) {
    ctx.font = '600 12px system-ui, sans-serif';
    ctx.textAlign = 'center';
    for (const z of f.zones) {
      const ring = geomPolys(z.geometry)[0]?.[0];
      if (!ring) continue;
      const [cx, cy] = ringCentroid(ring);
      const row = state.zoneRows.find((r) => r.zone_id === z.id);
      const cnt = row && row.count != null ? (row.avg ? `avg ${fmt(row.count)}` : row.count) + ` / ${z.capacity}` : '';
      label(ctx, z.name, v.X(cx), v.Y(cy) - 6);
      if (cnt) { ctx.font = '12px system-ui, sans-serif'; label(ctx, cnt, v.X(cx), v.Y(cy) + 9); ctx.font = '600 12px system-ui, sans-serif'; }
    }
  }
  // legend
  const showQ = $('l-quality').checked;
  $('heat-legend').hidden = showQ;
  $('quality-legend').hidden = !showQ;
  if (showQ) {
    $('legend-title').textContent = state.quality ? `Person height at the detector (${state.quality.detector_input_px} px input)` : 'Loading detection quality…';
    return;
  }
  $('legend-title').textContent = state.heatTitle || 'Occupancy';
  $('legend-mid').textContent = fmt(state.heatMax / 2, state.heatMax < 2 ? 2 : 0);
  $('legend-max').textContent = `≥ ${fmt(state.heatMax, state.heatMax < 2 ? 2 : 0)} ${state.heatUnit}`;
}

function label(ctx, text, x, y) {
  ctx.lineWidth = 3;
  ctx.strokeStyle = 'rgba(255,255,255,.9)';
  ctx.strokeText(text, x, y);
  ctx.fillStyle = '#191919';
  ctx.fillText(text, x, y);
}

function onHover(e) {
  const f = state.floor, v = state.view;
  if (!f || !v) return;
  const r = e.target.getBoundingClientRect();
  const px = e.clientX - r.left, py = e.clientY - r.top;
  const tip = $('tip');
  const cam = f.cameras.find((c) => Math.hypot(v.X(c.position.x) - px, v.Y(c.position.y) - py) < 10);
  let html = '';
  if (cam) {
    const st = camStatus(cam), h = cam.health;
    let stream = 'Simulated camera';
    if (!cam.simulated) {
      stream = st ? `${st.icon} ${st.label}` : 'No stream report yet';
      if (h && h.status === 'online') stream += ` · ${fmt(h.fps, 1)} fps · ${fmt(h.bitrate_kbps / 1000, 1)} Mbit/s`;
      if (h && h.status !== 'online' && h.last_error) stream += `<br><span class="muted">${escapeHTML(h.last_error)}</span>`;
      const rs = recStatus(cam);
      if (rs) {
        stream += `<br>${rs.icon} ${rs.label}`;
        if (cam.recording.mode !== 'off') stream += ` · keeps ${cam.recording.retention_days} days`;
      }
    }
    html = `<b>${escapeHTML(cam.name)}</b><br>${stream}<br>Range ${fmt(cam.max_range_m, 0)} m`;
  } else {
    const w = v.inv(px, py);
    if (w.x < f.origin_x || w.y < f.origin_y || w.x > f.origin_x + f.width_m || w.y > f.origin_y + f.height_m) { tip.hidden = true; return; }
    const ix = Math.floor((w.x - f.origin_x) / f.cell_m), iy = Math.floor((w.y - f.origin_y) / f.cell_m);
    const val = state.heat.get(`${ix},${iy}`) || 0;
    const zone = f.zones.find((z) => { const ring = geomPolys(z.geometry)[0]?.[0]; return ring && inRing(ring, w.x, w.y); });
    const blind = state.coverage && geomPolys(state.coverage.blind_spots).some((p) => inRing(p[0], w.x, w.y) && !p.slice(1).some((h) => inRing(h, w.x, w.y)));
    let what = `${fmt(val, state.heatMax < 2 ? 3 : 0)} ${state.heatUnit} in this cell`;
    if ($('l-quality').checked && state.quality) { // REQ-015-9
      const g = state.quality.grid;
      const q = state.qualityCells.get(`${Math.floor((w.x - g.origin_x) / g.cell_m)},${Math.floor((w.y - g.origin_y) / g.cell_m)}`);
      const cam = q && f.cameras.find((c) => c.id === q.cam);
      what = q ? `Detection quality: <b>${QUALITY[q.band].label}</b><br>${escapeHTML(cam ? cam.name : q.cam)} · a person is ${fmt(q.px, 0)} px tall at the detector`
        : 'Not seen by any camera';
    }
    html = `${zone ? `<b>${escapeHTML(zone.name)}</b><br>` : ''}${what}` +
      `<br><span class="muted">(${fmt(w.x)} m, ${fmt(w.y)} m)${blind ? ' · blind spot' : ''}</span>`;
  }
  tip.innerHTML = html;
  tip.hidden = false;
  tip.style.left = `${Math.min(px + 24, r.width - 180)}px`;
  tip.style.top = `${py + 20}px`;
}

init();
