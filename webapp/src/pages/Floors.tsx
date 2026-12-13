// Floor view (REQ-018-3, replaces the classic index.html): plan, heatmap, detection quality,
// camera views, blind spots and zones; live and history; presets, job selector and a time
// slider at the chosen step; tooltips; zone states with icon and label; coverage with quality
// bands and suggested ranges; a chart with a table view. Every view state is in the URL.
import { useEffect, useMemo, useRef, useState } from 'react';
import { Link, Navigate, useNavigate, useParams, useSearchParams } from 'react-router';
import { useQuery } from '@tanstack/react-query';
import { api, enc } from '../api/client';
import { floorRefs, useCoverage, useJobs, useQuality } from '../api/hooks';
import type { Camera, Floor, Heatmap, LiveFrame, TimeSeries, ZoneCount } from '../api/types';
import { useMe } from '../auth/me';
import { useSite } from '../auth/site';
import MapView, { type MapPointer } from '../components/MapView';
import { floorLayers } from '../components/floorLayers';
import { LineChart } from '../components/Chart';
import { placementOf, usePlanImage } from '../components/usePlan';
import { fromLngLat, lngLatBox, toLngLat } from '../lib/geo';
import { cellAt, key, LIVE_MAX, liveUpdate, mean, pickStep, scaleMax } from '../lib/heat';
import { geomPolys, inPolys, inRing } from '../lib/geometry';
import { fmt, toLocalInput } from '../lib/format';
import { QUALITY, camStatus, recStatus, zoneState } from '../lib/palette';

const PRESETS: [number, string][] = [[15, '15 min'], [60, '1 h'], [1440, '24 h'], [10080, '7 days']];

export function FloorsIndex() {
  const { site, sites, loading } = useSite();
  const { me } = useMe();
  const refs = floorRefs(sites, site?.id);
  if (loading) return <div className="page"><p className="muted">Loading…</p></div>;
  if (!sites.length) {
    return (
      <div className="page"><h1>Floors</h1>
        <p>{me.tenant ? `${me.tenant.name} has no sites yet.` : 'No tenant selected.'} {me.scope.includes('*') ? 'Add one under Admin › Sites.' : ''}</p>
      </div>
    );
  }
  if (!refs.length) {
    return (
      <div className="page"><h1>Floors</h1>
        <p>{me.scope.includes('*') ? 'This site has no floors yet. Add them under Admin › Sites.' : 'No floors in your assigned sites or buildings.'}</p>
      </div>
    );
  }
  return <Navigate to={`/floors/${enc(refs[0].id)}`} replace />;
}

interface ZoneRow { zone_id: string; name: string; count: number | null; capacity: number; avg?: boolean }

export default function FloorView() {
  const { floorId } = useParams();
  const [sp, setSp] = useSearchParams();
  const nav = useNavigate();
  const { can } = useMe();
  const { sites, site } = useSite();
  const canLive = can('live:read');
  const mode = sp.get('mode') === 'hist' || !canLive ? 'hist' : 'live';
  const set = (patch: Record<string, string | null>) => {
    const n = new URLSearchParams(sp);
    for (const [k, v] of Object.entries(patch)) if (v == null || v === '') n.delete(k); else n.set(k, v);
    setSp(n, { replace: true });
  };

  const floorQ = useQuery({ queryKey: ['floor', floorId], queryFn: () => api.get<Floor>(`/v1/floors/${enc(floorId!)}`), refetchInterval: 5000 });
  const f = floorQ.data;
  const cov = useCoverage(floorId).data ?? null;
  const [show, setShow] = useState({ plan: true, heat: true, quality: false, fov: true, blind: true, zones: true });
  const quality = useQuality(floorId, show.quality).data ?? null;
  const plan = usePlanImage(f);
  const pl = placementOf(f);

  // heat and zone counts, from live or history
  const [heat, setHeat] = useState<Map<string, number>>(new Map());
  const [heatMax, setHeatMax] = useState(LIVE_MAX);
  const [heatInfo, setHeatInfo] = useState({ title: '', unit: 'people' });
  const [zoneRows, setZoneRows] = useState<ZoneRow[]>([]);
  const [total, setTotal] = useState<{ title: string; value: string; sub: string }>({ title: 'People on floor now', value: '–', sub: '' });
  const [status, setStatus] = useState('');
  const [series, setSeries] = useState<TimeSeries | null>(null);
  const [slot, setSlot] = useState<number | null>(null); // time slider bucket

  const floorRef = useRef(f);
  floorRef.current = f;
  const baseZones = useMemo<ZoneRow[]>(() => (f?.zones ?? []).map((z) => ({ zone_id: z.id, name: z.name, count: null, capacity: z.capacity })), [f?.id, f?.version]); // eslint-disable-line react-hooks/exhaustive-deps

  // ---- live (REQ-006-4) ----
  useEffect(() => {
    if (mode !== 'live' || !floorId || !f) return;
    setHeat(new Map());
    setHeatMax(LIVE_MAX);
    setHeatInfo({ title: `People per ${f.cell_m} m cell (30 s average)`, unit: 'people' });
    setTotal({ title: 'People on floor now', value: '–', sub: '' });
    setZoneRows(baseZones);
    setStatus('Waiting for live data… (is vision-worker running?)');
    let stop = () => {};
    let retry = 0;
    const start = () => {
      stop = api.stream(`/v1/floors/${enc(floorId)}/live`, (data) => {
        const fr = JSON.parse(data) as LiveFrame;
        setHeat((h) => liveUpdate(h, fr.cells ?? []));
        setZoneRows((fr.zones ?? []).map((z: ZoneCount) => ({ ...z })));
        setTotal({ title: 'People on floor now', value: String(fr.total), sub: `in camera coverage · updated ${new Date(fr.ts_ms).toLocaleTimeString()}` });
        setStatus('Live');
      }, () => {
        setStatus('Live stream interrupted, reconnecting…');
        retry = window.setTimeout(start, 3000);
      });
    };
    start();
    return () => { stop(); clearTimeout(retry); };
  }, [mode, floorId, f?.id]); // eslint-disable-line react-hooks/exhaustive-deps

  // ---- history (REQ-006-5) ----
  const now = Date.now();
  const preset = Number(sp.get('preset') ?? (sp.get('from') ? 0 : 60));
  const from = sp.get('from') ? new Date(sp.get('from')!) : new Date(now - preset * 60000);
  const to = sp.get('to') ? new Date(sp.get('to')!) : new Date(now + 60000);
  const job = sp.get('job') ?? '';
  const metric = sp.get('metric') === 'dwell' ? 'dwell' : 'occupancy';
  const [histKey, setHistKey] = useState(0);
  const jobs = useJobs(mode === 'hist' ? 10000 : undefined).data;
  const floorJobs = (jobs ?? []).filter((j) => j.floor_id === floorId);
  const step = pickStep(to.getTime() - from.getTime());

  useEffect(() => {
    if (mode !== 'hist' || !floorId || !f) return;
    if (!(to > from)) { setStatus('“To” must be after “From”.'); return; }
    let alive = true;
    const q = `from=${from.toISOString()}&to=${to.toISOString()}&job=${enc(job)}`;
    setStatus('Loading…');
    setSlot(null);
    Promise.all([
      api.get<Heatmap>(`/v1/floors/${enc(floorId)}/heatmap?${q}&metric=${metric}`),
      api.get<TimeSeries>(`/v1/floors/${enc(floorId)}/timeseries?${q}&step=${step}`),
    ]).then(([hm, ts]) => {
      if (!alive) return;
      applyHeat(hm, f);
      setSeries(ts);
      const totals = ts.total.map((p) => p.value);
      const avg = mean(totals);
      const peak = ts.total.reduce<typeof ts.total[0] | null>((m, p) => (!m || p.value > m.value ? p : m), null);
      setTotal({
        title: 'Average people on floor',
        value: avg == null ? '–' : fmt(avg),
        sub: peak ? `peak ${fmt(peak.value)} at ${new Date(peak.t).toLocaleString()}` : 'no data in range',
      });
      setZoneRows(f.zones.map((z) => {
        const s = ts.zones[z.id] ?? [];
        return { zone_id: z.id, name: z.name, count: mean(s.map((p) => p.value)), capacity: z.capacity, avg: true };
      }));
      setStatus(`${hm.frames.toLocaleString()} seconds of data · ${hm.tier} tier${job ? ' · ' + job : ''}`);
    }).catch((e) => alive && setStatus(`History: ${e.message}`));
    return () => { alive = false; };
    // The query is keyed by its parameters; histKey re-runs it on demand.
  }, [mode, floorId, f?.id, sp.toString(), histKey]); // eslint-disable-line react-hooks/exhaustive-deps

  function applyHeat(hm: Heatmap, fl: Floor) {
    setHeat(new Map(hm.cells.map((c) => [key(c.ix, c.iy), c.value])));
    setHeatMax(scaleMax(hm.cells.map((c) => c.value)));
    setHeatInfo({
      title: hm.metric === 'dwell' ? 'Person-seconds per cell' : `Mean people per ${fl.cell_m} m cell`,
      unit: hm.metric === 'dwell' ? 'person-s' : 'people',
    });
  }

  // time slider: the heatmap of one bucket
  useEffect(() => {
    if (mode !== 'hist' || slot == null || !series || !f || !floorId) return;
    const p = series.total[slot];
    if (!p) return;
    const t0 = new Date(p.t), t1 = new Date(t0.getTime() + series.step_s * 1000);
    let alive = true;
    api.get<Heatmap>(`/v1/floors/${enc(floorId)}/heatmap?from=${t0.toISOString()}&to=${t1.toISOString()}&job=${enc(job)}&metric=${metric}`)
      .then((hm) => { if (alive) { applyHeat(hm, f); setStatus(`Heatmap of ${t0.toLocaleString()} – ${t1.toLocaleTimeString()}`); } })
      .catch((e) => alive && setStatus(`History: ${e.message}`));
    return () => { alive = false; };
  }, [slot]); // eslint-disable-line react-hooks/exhaustive-deps

  // ---- hover tooltip (REQ-018-3) ----
  const [tip, setTip] = useState<{ px: [number, number]; html: React.ReactNode } | null>(null);
  const onHover = (p: MapPointer | null) => {
    if (!p || !f) { setTip(null); return; }
    const [x, y] = fromLngLat(pl, p.lngLat[0], p.lngLat[1]);
    setTip(tooltip(f, x, y, p, { heat, heatMax, unit: heatInfo.unit, quality: show.quality ? quality : null, blind: show.blind ? cov?.blind_spots ?? null : null, pl }));
  };

  const zoneText = useMemo(() => new Map(zoneRows.filter((r) => r.count != null).map((r) => [r.zone_id, `${r.avg ? `avg ${fmt(r.count)}` : r.count} / ${r.capacity}`])), [zoneRows]);
  const layers = useMemo(() => (f ? floorLayers({ pl, floor: f, coverage: cov, quality, plan, heat, heatMax, show, zoneText }) : []),
    [f, cov, quality, plan, heat, heatMax, show, zoneText, pl]);

  if (floorQ.isError) return <div className="page"><h1>Floor not found</h1><p className="muted">{String((floorQ.error as Error).message)}</p><Link to="/floors">All floors</Link></div>;
  if (!f) return <div className="page"><p className="muted">Loading floor…</p></div>;

  const refs = floorRefs(sites, site?.id);
  const box = lngLatBox(pl, f.origin_x, f.origin_y, f.width_m, f.height_m);
  const setPreset = (min: number) => set({ preset: String(min), from: null, to: null, job: null });

  return (
    <div className="split">
      <div className="mapcol">
        <div className="toolbar">
          <label>Floor{' '}
            <select value={f.id} onChange={(e) => nav(`/floors/${enc(e.target.value)}?${sp}`)}>
              {!refs.some((r) => r.id === f.id) && <option value={f.id}>{f.name}</option>}
              {refs.map((r) => <option key={r.id} value={r.id}>{r.buildingName} › {r.name}</option>)}
            </select>
          </label>
          <div className="seg" role="tablist" aria-label="Mode">
            {canLive && <button role="tab" aria-selected={mode === 'live'} className={mode === 'live' ? 'on' : ''} onClick={() => set({ mode: null })}>Live</button>}
            <button role="tab" aria-selected={mode === 'hist'} className={mode === 'hist' ? 'on' : ''} onClick={() => set({ mode: 'hist' })}>History</button>
          </div>
          <fieldset className="layers"><legend className="sr">Layers</legend>
            {f.plan?.transform && <Toggle label="Plan" v={show.plan} on={(v) => setShow({ ...show, plan: v })} />}
            <Toggle label="Heatmap" v={show.heat} on={(v) => setShow({ ...show, heat: v, quality: v ? false : show.quality })} />
            <Toggle label="Detection quality" v={show.quality} on={(v) => setShow({ ...show, quality: v, heat: v ? false : show.heat })} />
            <Toggle label="Camera views" v={show.fov} on={(v) => setShow({ ...show, fov: v })} />
            <Toggle label="Blind spots" v={show.blind} on={(v) => setShow({ ...show, blind: v })} />
            <Toggle label="Zones" v={show.zones} on={(v) => setShow({ ...show, zones: v })} />
          </fieldset>
          {can('config:write') && <Link className="btn" to={`/editor/${enc(f.id)}`}>Edit floor</Link>}
          <span className="muted" role="status">{status}</span>
        </div>
        {mode === 'hist' && (
          <div className="toolbar sub">
            <div className="seg" aria-label="Time range">
              {PRESETS.map(([m, l]) => <button key={m} className={!sp.get('from') && !job && preset === m ? 'on' : ''} onClick={() => setPreset(m)}>{l}</button>)}
            </div>
            <label>From <input type="datetime-local" value={toLocalInput(from)} onChange={(e) => set({ from: new Date(e.target.value).toISOString(), to: to.toISOString(), preset: null })} /></label>
            <label>To <input type="datetime-local" value={toLocalInput(to)} onChange={(e) => set({ to: new Date(e.target.value).toISOString(), from: from.toISOString(), preset: null })} /></label>
            <label>Source{' '}
              <select value={job} onChange={(e) => {
                const j = floorJobs.find((x) => x.id === e.target.value);
                set(j ? { job: j.id, from: j.from, to: j.to, preset: null } : { job: null });
              }}>
                <option value="">Live cameras</option>
                {floorJobs.map((j) => (
                  <option key={j.id} value={j.id}>
                    Replay {new Date(j.from).toLocaleString()} → {new Date(j.to).toLocaleTimeString()} ({j.status}{j.status === 'running' ? ` ${Math.round(j.progress * 100)}%` : ''})
                  </option>
                ))}
              </select>
            </label>
            <label>Metric{' '}
              <select value={metric} onChange={(e) => set({ metric: e.target.value === 'dwell' ? 'dwell' : null })}>
                <option value="occupancy">Occupancy</option>
                <option value="dwell">Dwell</option>
              </select>
            </label>
            <button onClick={() => setHistKey((k) => k + 1)}>Reload</button>
          </div>
        )}
        <MapView layers={layers} box={box} fitKey={f.id} label={`Map of ${f.name}`} onHover={onHover}>
          {tip && <div className="tip" style={{ left: tip.px[0] + 16, top: tip.px[1] + 16 }}>{tip.html}</div>}
        </MapView>
        {mode === 'hist' && series && series.total.length > 1 && (
          <div className="slider">
            <label htmlFor="slot">Time ({series.step_s >= 60 ? `${series.step_s / 60} min` : `${series.step_s} s`} steps)</label>
            <input id="slot" type="range" min={0} max={series.total.length - 1} value={slot ?? series.total.length - 1}
              onChange={(e) => setSlot(Number(e.target.value))} aria-valuetext={slot == null ? 'whole range' : new Date(series.total[slot].t).toLocaleString()} />
            <span className="muted">{slot == null ? 'Whole range' : new Date(series.total[slot].t).toLocaleString()}</span>
            {slot != null && <button onClick={() => { setSlot(null); setHistKey((k) => k + 1); }}>Whole range</button>}
          </div>
        )}
        <Legend quality={show.quality} qualityPx={quality?.detector_input_px} title={heatInfo.title || 'Occupancy'} max={heatMax} unit={heatInfo.unit} />
      </div>

      <aside className="panel">
        <section className="card">
          <h2>{total.title}</h2>
          <div className="hero">{total.value}</div>
          <div className="muted">{total.sub}</div>
        </section>
        <section className="card">
          <h2>Zones</h2>
          <ul className="zones">
            {(zoneRows.length ? zoneRows : baseZones).map((z) => <ZoneItem key={z.zone_id} z={z} />)}
          </ul>
        </section>
        {mode === 'hist' && (
          <section className="card">
            <h2>Average people on floor</h2>
            {series ? <LineChart points={series.total} unit="people" label="Average people on floor over time" marker={slot} /> : <p className="muted">Loading…</p>}
          </section>
        )}
        <CoverageCard f={f} />
        <section className="card">
          <h2>Cameras</h2>
          <ul className="cams">
            {f.cameras.map((c) => <CamItem key={c.id} c={c} />)}
          </ul>
        </section>
      </aside>
    </div>
  );
}

function Toggle({ label, v, on }: { label: string; v: boolean; on: (v: boolean) => void }) {
  return <label><input type="checkbox" checked={v} onChange={(e) => on(e.target.checked)} /> {label}</label>;
}

function ZoneItem({ z }: { z: ZoneRow }) {
  const pct = z.count != null && z.capacity ? (100 * z.count) / z.capacity : null;
  const st = pct == null ? null : zoneState(pct);
  return (
    <li>
      <div className="zrow">
        <span>{z.name}</span>
        <span>
          {z.count == null ? '–' : z.avg ? `avg ${fmt(z.count)}` : z.count} / {z.capacity}
          {st && <span className="state"><b style={{ color: st.color }} aria-hidden="true">{st.icon}</b>{st.label}</span>}
        </span>
      </div>
      <div className="zbar"><i style={{ width: `${Math.min(100, pct ?? 0)}%`, background: st ? st.color : '#ccc' }} /></div>
    </li>
  );
}

function CamItem({ c }: { c: Camera }) {
  const { can } = useMe();
  const st = camStatus(c), rs = recStatus(c), h = c.health;
  return (
    <li>
      <span>
        <Link to={`/cameras/${enc(c.id)}`}>{c.name}</Link>
        {can('config:write') && <Link className="sm" to={`/calibrate/${enc(c.id)}`}>Calibrate</Link>}
      </span>
      <span className="muted">
        {c.simulated ? 'simulated' : st ? <><span style={{ color: st.color }} aria-hidden="true">{st.icon}</span> {st.label}</> : 'no stream report'}
        {!c.simulated && h?.status === 'online' && ` · ${fmt(h.fps, 0)} fps · ${h.width}×${h.height} ${h.codec}`}
        {rs && <><br /><span style={{ color: rs.color }} aria-hidden="true">{rs.icon}</span> {rs.label}</>}
        {c.calibration_error_m != null && ` · ±${fmt(c.calibration_error_m, 2)} m`}
      </span>
    </li>
  );
}

export function CoverageCard({ f }: { f: Floor }) {
  const c = useCoverage(f.id).data;
  if (!c) return <section className="card"><h2>Coverage</h2><p className="muted">Loading…</p></section>;
  const qa = c.quality_area_m2;
  const bands = ['good', 'fair', 'poor'] as const;
  const pct = (a: number) => (100 * a) / c.walkable_area_m2;
  const names = new Map(f.cameras.map((cam) => [cam.id, cam.name]));
  const short = (c.cameras ?? []).filter((r) => r.suggested_max_range_m != null && r.suggested_max_range_m <= r.max_range_m - 1);
  return (
    <section className="card">
      <h2>Coverage</h2>
      <div className="kv"><span>Walkable area covered</span><b>{fmt(c.coverage_pct)} %</b></div>
      <div className="kv"><span>Seen by 2+ cameras</span><b>{fmt(c.overlap_area_m2, 0)} m²</b></div>
      <ul className="covzones">
        {c.zones.map((z) => <li key={z.zone_id}><span>{z.name}</span><span>{fmt(z.coverage_pct, 0)} %</span></li>)}
      </ul>
      {qa && c.walkable_area_m2 > 0 && (
        <div className="covquality">
          <div className="kv"><span>Detection quality (share of walkable area)</span></div>
          <div className="qbar" role="img" aria-label={bands.map((b) => `${QUALITY[b].label} ${fmt(pct(qa[b]), 0)} %`).join(', ')}>
            {bands.map((b) => <i key={b} style={{ width: `${pct(qa[b])}%`, background: QUALITY[b].color }} />)}
          </div>
          {bands.map((b) => <div className="kv" key={b}><span><i className={`sw q-${b}`} /> {QUALITY[b].label}</span><b>{fmt(pct(qa[b]), 0)} %</b></div>)}
        </div>
      )}
      {short.length > 0 && (
        <ul className="covzones">
          <li className="muted"><span>Detects people only up to</span></li>
          {short.map((r) => <li key={r.camera_id}><span>{names.get(r.camera_id) ?? r.camera_id}</span><span>{fmt(r.suggested_max_range_m, 1)} m of {fmt(r.max_range_m, 0)} m</span></li>)}
        </ul>
      )}
    </section>
  );
}

function Legend({ quality, qualityPx, title, max, unit }: { quality: boolean; qualityPx?: number; title: string; max: number; unit: string }) {
  const d = max < 2 ? 2 : 0;
  return (
    <div className="legend">
      {quality ? (
        <>
          <span>{qualityPx ? `Person height at the detector (${qualityPx} px input)` : 'Loading detection quality…'}</span>
          <span className="qlegend">{(['good', 'fair', 'poor'] as const).map((b) => <span className="key" key={b}><i className={`sw q-${b}`} /> {QUALITY[b].label}</span>)}</span>
        </>
      ) : (
        <>
          <span>{title}</span>
          <div className="rampbox"><div className="ramp" /><div className="ticks"><span>0</span><span>{fmt(max / 2, d)}</span><span>≥ {fmt(max, d)} {unit}</span></div></div>
        </>
      )}
      <span className="key"><i className="sw fov" /> Camera view</span>
      <span className="key"><i className="sw blind" /> Blind spot</span>
    </div>
  );
}

interface TipCtx {
  heat: Map<string, number>; heatMax: number; unit: string;
  quality: import('../api/types').Quality | null; blind: import('../api/types').GeoAny | null;
  pl: import('../lib/geo').Placement;
}

function tooltip(f: Floor, x: number, y: number, p: MapPointer, c: TipCtx): { px: [number, number]; html: React.ReactNode } | null {
  // a camera within 10 px
  const cam = f.cameras.find((k) => {
    const [sx, sy] = p.project(toLngLat(c.pl, k.position.x, k.position.y));
    return Math.hypot(sx - p.px[0], sy - p.px[1]) < 10;
  });
  if (cam) {
    const st = camStatus(cam), h = cam.health, rs = recStatus(cam);
    return {
      px: p.px,
      html: (
        <>
          <b>{cam.name}</b><br />
          {cam.simulated ? 'Simulated camera' : st ? `${st.icon} ${st.label}` : 'No stream report yet'}
          {!cam.simulated && h?.status === 'online' && ` · ${fmt(h.fps, 1)} fps · ${fmt(h.bitrate_kbps / 1000, 1)} Mbit/s`}
          {!cam.simulated && h && h.status !== 'online' && h.last_error && <><br /><span className="muted">{h.last_error}</span></>}
          {rs && <><br />{rs.icon} {rs.label}{cam.recording && cam.recording.mode !== 'off' ? ` · keeps ${cam.recording.retention_days} days` : ''}</>}
          <br />Range {fmt(cam.max_range_m, 0)} m
        </>
      ),
    };
  }
  if (x < f.origin_x || y < f.origin_y || x > f.origin_x + f.width_m || y > f.origin_y + f.height_m) return null;
  const [ix, iy] = cellAt(f.origin_x, f.origin_y, f.cell_m, x, y);
  const val = c.heat.get(key(ix, iy)) ?? 0;
  const zone = f.zones.find((z) => { const ring = geomPolys(z.geometry)[0]?.[0]; return ring && inRing(ring, x, y); });
  const blind = c.blind ? inPolys(geomPolys(c.blind), x, y) : false;
  let what: React.ReactNode = `${fmt(val, c.heatMax < 2 ? 3 : 0)} ${c.unit} in this cell`;
  if (c.quality) {
    const g = c.quality.grid;
    const [qx, qy] = cellAt(g.origin_x, g.origin_y, g.cell_m, x, y);
    const q = c.quality.cells.find((k) => k[0] === qx && k[1] === qy);
    const qc = q && f.cameras.find((k) => k.id === q[2]);
    what = q ? <>Detection quality: <b>{QUALITY[q[4]].label}</b><br />{qc ? qc.name : q[2]} · a person is {fmt(q[3], 0)} px tall at the detector</> : 'Not seen by any camera';
  }
  return {
    px: p.px,
    html: <>{zone && <><b>{zone.name}</b><br /></>}{what}<br /><span className="muted">({fmt(x)} m, {fmt(y)} m){blind ? ' · blind spot' : ''}</span></>,
  };
}

