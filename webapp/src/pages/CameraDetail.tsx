// Camera page (REQ-018-4): snapshot (video:view), recording timeline and policy, ROI and
// calibration, health, and the camera on its floor.
import { useEffect, useMemo, useState } from 'react';
import { Link, useParams } from 'react-router';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { api, enc } from '../api/client';
import { useCamera, useCoverage, useFloor } from '../api/hooks';
import type { Camera, RecordedIntervals } from '../api/types';
import { useMe } from '../auth/me';
import MapView from '../components/MapView';
import { floorLayers } from '../components/floorLayers';
import { placementOf } from '../components/usePlan';
import { lngLatBox } from '../lib/geo';
import { bytes, dateTime, fmt } from '../lib/format';
import { camStatus, fitGrade, recStatus } from '../lib/palette';

export default function CameraDetail() {
  const { cameraId } = useParams();
  const { can } = useMe();
  const q = useCamera(cameraId);
  const c = q.data;
  if (q.isError) return <div className="page"><h1>Camera not found</h1><Link to="/cameras">All cameras</Link></div>;
  if (!c) return <div className="page muted">Loading…</div>;
  const st = camStatus(c), h = c.health, g = c.calibration_error_m != null ? fitGrade(c.calibration_error_m) : null;
  return (
    <div className="page">
      <p><Link to="/cameras">← Cameras</Link></p>
      <h1>{c.name} <span className="muted">{c.id}</span></h1>
      <div className="row" style={{ marginBottom: 12 }}>
        {can('config:write') && <Link className="btn" to={`/calibrate/${enc(c.id)}`}>Calibrate and ROI</Link>}
        <Link className="btn" to={`/floors/${enc(c.floor_id)}`}>Open floor</Link>
      </div>
      <div className="cards">
        <section className="card">
          <h2>Stream</h2>
          {c.simulated ? <p>Simulated camera</p> : (
            <>
              <p>{st ? <span className="badge"><span style={{ color: st.color }} aria-hidden="true">{st.icon}</span> {st.label}</span> : 'No stream report yet'}</p>
              {h && <>
                <div className="kv"><span>Frame rate</span><b>{fmt(h.fps, 1)} fps</b></div>
                <div className="kv"><span>Bitrate</span><b>{fmt(h.bitrate_kbps / 1000, 1)} Mbit/s</b></div>
                <div className="kv"><span>Video</span><b>{h.width}×{h.height} {h.codec}</b></div>
                <div className="kv"><span>Last frame</span><b>{h.last_frame_at ? dateTime(h.last_frame_at) : '–'}</b></div>
                <div className="kv"><span>Reconnects</span><b>{h.reconnects}</b></div>
                {h.last_error && <p className="muted">{h.last_error}</p>}
              </>}
            </>
          )}
          <div className="kv"><span>Vendor</span><b>{c.vendor || '–'} {c.model}</b></div>
          <div className="kv"><span>Credentials</span><b>{c.has_credentials ? 'Stored (never shown)' : 'None'}</b></div>
          <div className="kv"><span>Analytics</span><b>{fmt(c.analytics_fps, 0)} fps · {c.image_w}×{c.image_h}</b></div>
          <div className="kv"><span>Range</span><b>{fmt(c.max_range_m, 0)} m</b></div>
        </section>
        <section className="card">
          <h2>Calibration</h2>
          {g ? <p><span className="badge"><span style={{ color: g.color }} aria-hidden="true">{g.icon}</span> {g.label} ±{fmt(c.calibration_error_m, 2)} m RMS</span></p> : <p className="muted">Not calibrated from point pairs.</p>}
          <div className="kv"><span>Point pairs</span><b>{c.calibration_points?.length ?? 0}</b></div>
          <div className="kv"><span>Region of interest</span><b>{c.roi?.length ? `${c.roi.length} vertices` : 'Whole image'}</b></div>
          <div className="kv"><span>Position</span><b>({fmt(c.position.x)} m, {fmt(c.position.y)} m)</b></div>
          {c.pose && <div className="kv"><span>Height, heading, tilt</span><b>{fmt(c.pose.height_m)} m, {fmt(c.pose.yaw_deg, 0)}°, {fmt(c.pose.tilt_deg, 0)}°</b></div>}
        </section>
        <RecordingCard c={c} />
      </div>
      {can('video:view') && <Snapshot c={c} />}
      <CameraOnFloor c={c} />
    </div>
  );
}

function Snapshot({ c }: { c: Camera }) {
  const [snap, setSnap] = useState<{ url: string; meta: string } | null>(null);
  const [err, setErr] = useState('');
  const [n, setN] = useState(0);
  useEffect(() => {
    let url = '';
    let alive = true;
    api.blob(`/v1/cameras/${enc(c.id)}/snapshot`).then((b) => {
      url = b.url;
      if (!alive) return;
      const syn = b.headers.get('X-Synthetic') === 'true';
      const at = b.headers.get('X-Captured-At');
      setSnap({ url: b.url, meta: `${b.headers.get('X-Source-Size') ?? ''}${syn ? ' · synthetic (simulated camera)' : at ? ` · captured ${new Date(at).toLocaleTimeString()}` : ''}` });
      setErr('');
    }).catch((e) => alive && setErr((e as Error).message));
    return () => { alive = false; if (url) URL.revokeObjectURL(url); };
  }, [c.id, n]);
  return (
    <section className="card" style={{ marginTop: 12 }}>
      <h2>Snapshot <span className="muted">{snap?.meta}</span> <button className="link" onClick={() => setN(n + 1)}>Refresh</button></h2>
      {err ? <p className="muted">Snapshot unavailable: {err}</p> : snap ? <img className="snapshot" src={snap.url} alt={`Current view of ${c.name}`} style={{ maxHeight: 420 }} /> : <p className="muted">Loading…</p>}
    </section>
  );
}

function RecordingCard({ c }: { c: Camera }) {
  const { can } = useMe();
  const qc = useQueryClient();
  const rs = recStatus(c);
  const rec = c.recording;
  const [mode, setMode] = useState(rec?.mode ?? 'off');
  const [days, setDays] = useState(rec?.retention_days ?? 7);
  const [msg, setMsg] = useState('');
  const to = useMemo(() => new Date(), []);
  const from = useMemo(() => new Date(to.getTime() - 24 * 3600 * 1000), [to]);
  const iv = useQuery({
    queryKey: ['recordings', c.id],
    queryFn: () => api.get<RecordedIntervals>(`/v1/cameras/${enc(c.id)}/recordings?from=${from.toISOString()}&to=${to.toISOString()}`),
    enabled: can('video:view') && !c.simulated,
  });
  const save = async () => {
    try {
      await api.send('PUT', `/v1/cameras/${enc(c.id)}/recording`, { mode, schedule: mode === 'scheduled' ? rec?.schedule ?? [] : [], retention_days: days });
      setMsg('Saved; the recorder applies it at once.');
      await qc.invalidateQueries({ queryKey: ['camera', c.id] });
    } catch (e) { setMsg(`Not saved: ${(e as Error).message}`); }
  };
  if (c.simulated) return <section className="card"><h2>Recording</h2><p className="muted">Simulated cameras are not recorded.</p></section>;
  const span = to.getTime() - from.getTime();
  return (
    <section className="card">
      <h2>Recording</h2>
      <p>{rs ? <span className="badge"><span style={{ color: rs.color }} aria-hidden="true">{rs.icon}</span> {rs.label}</span> : '–'}</p>
      {rec && <>
        <div className="kv"><span>Stored</span><b>{bytes(rec.bytes)} ({bytes(rec.bytes_per_day)}/day)</b></div>
        <div className="kv"><span>Oldest</span><b>{rec.oldest_segment_start ? dateTime(rec.oldest_segment_start) : '–'}</b></div>
        {rec.mode === 'scheduled' && <div className="kv"><span>Schedule</span><b>{(rec.schedule ?? []).map((w) => `${w.days.join(',')} ${w.from}–${w.to}`).join('; ') || '–'}</b></div>}
      </>}
      {iv.data && (
        <>
          <h3>Last 24 hours</h3>
          <div className="timeline" role="img" aria-label={`${(iv.data.intervals ?? []).length} recorded intervals in the last 24 hours`}>
            {(iv.data.intervals ?? []).map((i) => {
              const a = (new Date(i.start).getTime() - from.getTime()) / span, b = (new Date(i.end).getTime() - from.getTime()) / span;
              return <i key={i.start} style={{ left: `${a * 100}%`, width: `${Math.max(0.2, (b - a) * 100)}%` }} title={`${dateTime(i.start)} – ${dateTime(i.end)}`} />;
            })}
          </div>
          <div className="timeline-axis"><span>{from.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}</span><span>now</span></div>
        </>
      )}
      {can('config:write') && (
        <div className="row">
          <select aria-label="Recording mode" value={mode} onChange={(e) => setMode(e.target.value as typeof mode)}>
            <option value="off">Off</option><option value="continuous">Continuous</option>
            {rec?.schedule?.length ? <option value="scheduled">Schedule</option> : null}
          </select>
          <label>Keep <input type="number" min={1} max={365} value={days} onChange={(e) => setDays(Number(e.target.value))} style={{ width: 60 }} /> days</label>
          <button onClick={() => void save()}>Save</button>
          <span className="muted">{msg}</span>
        </div>
      )}
    </section>
  );
}

function CameraOnFloor({ c }: { c: Camera }) {
  const f = useFloor(c.floor_id).data;
  const cov = useCoverage(c.floor_id).data ?? null;
  const pl = placementOf(f);
  const layers = useMemo(() => (f ? floorLayers({ pl, floor: f, coverage: cov, show: { plan: false, heat: false, quality: false, fov: true, blind: true, zones: true }, highlightCamera: c.id }) : []), [f, cov, pl, c.id]);
  if (!f) return null;
  return (
    <section className="card" style={{ marginTop: 12, height: 420, display: 'flex', flexDirection: 'column' }}>
      <h2>On {f.name}</h2>
      <MapView layers={layers} box={lngLatBox(pl, f.origin_x, f.origin_y, f.width_m, f.height_m)} fitKey={f.id} label={`${c.name} on ${f.name}`} />
    </section>
  );
}
