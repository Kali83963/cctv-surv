// Cameras (REQ-018-4): health, recording state, calibration error and floor, with filters by
// site, floor and state. Health refreshes every 5 s (REQ-009-5).
import { Link, useSearchParams } from 'react-router';
import { enc } from '../api/client';
import { floorRefs, useCamerasOf } from '../api/hooks';
import type { Camera } from '../api/types';
import { useMe } from '../auth/me';
import { useSite } from '../auth/site';
import { fmt } from '../lib/format';
import { camStatus, fitGrade, recStatus } from '../lib/palette';

export function healthKey(c: Camera): string {
  if (c.simulated) return 'simulated';
  return c.health?.status ?? 'unknown';
}

export const HEALTH_FILTERS: [string, string][] = [
  ['', 'Any state'], ['online', 'Online'], ['connecting', 'Connecting'], ['offline', 'Offline'], ['unknown', 'No stream report'], ['simulated', 'Simulated'],
];

export default function Cameras() {
  const { sites, site } = useSite();
  const { can } = useMe();
  const [sp, setSp] = useSearchParams();
  const siteId = sp.get('site') ?? site?.id ?? '';
  const floorId = sp.get('floor') ?? '';
  const state = sp.get('state') ?? '';
  const refs = floorRefs(sites, siteId || null);
  const ids = (floorId ? refs.filter((r) => r.id === floorId) : refs).map((r) => r.id);
  const q = useCamerasOf(ids);
  const byFloor = new Map(refs.map((r) => [r.id, r]));
  const rows = (q.data ?? []).filter((r) => !state || healthKey(r.camera) === state);
  const set = (k: string, v: string) => {
    const n = new URLSearchParams(sp);
    if (v) n.set(k, v); else n.delete(k);
    if (k === 'site') n.delete('floor');
    setSp(n, { replace: true });
  };
  return (
    <div className="page">
      <h1>Cameras</h1>
      <div className="filters">
        <label>Site{' '}
          <select value={siteId} onChange={(e) => set('site', e.target.value)}>
            <option value="">All sites</option>
            {sites.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}
          </select>
        </label>
        <label>Floor{' '}
          <select value={floorId} onChange={(e) => set('floor', e.target.value)}>
            <option value="">All floors</option>
            {refs.map((r) => <option key={r.id} value={r.id}>{r.buildingName} › {r.name}</option>)}
          </select>
        </label>
        <label>State{' '}
          <select value={state} onChange={(e) => set('state', e.target.value)}>
            {HEALTH_FILTERS.map(([v, l]) => <option key={v} value={v}>{l}</option>)}
          </select>
        </label>
        {can('config:write') && <Link className="btn primary" to="/cameras/new">Add camera</Link>}
      </div>
      {q.isError && <p>{(q.error as Error).message}</p>}
      {q.isPending && ids.length > 0 && <p className="muted">Loading…</p>}
      <table className="list">
        <thead><tr><th>Camera</th><th>Floor</th><th>Stream</th><th>Recording</th><th>Calibration</th></tr></thead>
        <tbody>
          {rows.map(({ camera: c }) => {
            const st = camStatus(c), rs = recStatus(c), h = c.health, ref = byFloor.get(c.floor_id);
            const g = c.calibration_error_m != null ? fitGrade(c.calibration_error_m) : null;
            return (
              <tr key={c.id}>
                <td><Link to={`/cameras/${enc(c.id)}`}>{c.name}</Link><div className="muted">{c.id}{c.vendor ? ` · ${c.vendor} ${c.model}` : ''}</div></td>
                <td>{ref ? <Link to={`/floors/${enc(c.floor_id)}`}>{ref.buildingName} › {ref.name}</Link> : c.floor_id}</td>
                <td>
                  {c.simulated ? <span className="muted">Simulated</span> : st
                    ? <span className="badge"><span style={{ color: st.color }} aria-hidden="true">{st.icon}</span> {st.label}</span>
                    : <span className="muted">No stream report</span>}
                  {h?.status === 'online' && <div className="muted">{fmt(h.fps, 0)} fps · {h.width}×{h.height} {h.codec}</div>}
                  {h && h.status !== 'online' && h.last_error && <div className="muted">{h.last_error}</div>}
                </td>
                <td>{rs ? <span className="badge"><span style={{ color: rs.color }} aria-hidden="true">{rs.icon}</span> {rs.label}</span> : <span className="muted">–</span>}</td>
                <td>{g ? <span className="badge"><span style={{ color: g.color }} aria-hidden="true">{g.icon}</span> {g.label} ±{fmt(c.calibration_error_m, 2)} m</span> : <span className="muted">Not calibrated</span>}</td>
              </tr>
            );
          })}
          {q.data && !rows.length && <tr><td colSpan={5} className="muted">No cameras match.</td></tr>}
        </tbody>
      </table>
    </div>
  );
}
