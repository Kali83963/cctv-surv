// Add camera (REQ-018-4): ONVIF discovery and probing (SPEC-008), credentials into a password
// field that is cleared after use and never shown again (the API never returns them), and the
// camera placed on its floor by clicking the map.
import { useMemo, useState } from 'react';
import { useNavigate } from 'react-router';
import { useQueryClient } from '@tanstack/react-query';
import { ApiError, api, enc } from '../api/client';
import { floorRefs, useCoverage, useFloor } from '../api/hooks';
import type { Camera, CameraInput, DiscoveredDevice, OnvifDevice, OnvifProfile } from '../api/types';
import { useSite } from '../auth/site';
import MapView from '../components/MapView';
import { floorLayers } from '../components/floorLayers';
import { placementOf } from '../components/usePlan';
import { fromLngLat, lngLatBox } from '../lib/geo';
import { fmt } from '../lib/format';

/** The stream URI without any user:password@ a camera may put in it (REQ-008-5). */
export function stripUserInfo(uri: string): string {
  try {
    const u = new URL(uri);
    u.username = '';
    u.password = '';
    return u.toString();
  } catch {
    return uri;
  }
}

/** A camera id from a name: 1-64 of A-Z a-z 0-9 _ -. */
export function slugId(s: string): string {
  return s.toLowerCase().replace(/[^a-z0-9_-]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 64);
}

export default function AddCamera() {
  const nav = useNavigate();
  const qc = useQueryClient();
  const { sites, site } = useSite();
  const refs = floorRefs(sites, site?.id);

  // step 1: find the device
  const [found, setFound] = useState<DiscoveredDevice[] | null>(null);
  const [note, setNote] = useState('');
  const [address, setAddress] = useState('');
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [device, setDevice] = useState<OnvifDevice | null>(null);
  const [profile, setProfile] = useState<OnvifProfile | null>(null);
  const [busy, setBusy] = useState('');
  const [err, setErr] = useState('');

  // step 2: describe and place it
  const [floorId, setFloorId] = useState(refs[0]?.id ?? '');
  const [name, setName] = useState('');
  const [id, setId] = useState('');
  const [pos, setPos] = useState<[number, number] | null>(null);
  const [pose, setPose] = useState({ height_m: 3, yaw_deg: 0, tilt_deg: 30, hfov_deg: 90 });
  const [range, setRange] = useState(20);
  const [fps, setFps] = useState(5);
  const [simulated, setSimulated] = useState(false);

  const discover = async () => {
    setBusy('Searching the camera network…'); setErr('');
    try {
      const r = await api.send<{ devices: DiscoveredDevice[]; note: string }>('POST', '/v1/onvif/discover', { timeout_ms: 3000 });
      setFound(r.devices ?? []);
      setNote(r.note);
    } catch (e) { setErr((e as Error).message); }
    setBusy('');
  };

  const probe = async () => {
    setBusy('Probing…'); setErr('');
    try {
      const d = await api.send<OnvifDevice>('POST', '/v1/onvif/probe', { address, username, password });
      setDevice(d);
      const p = d.profiles.find((x) => x.token === d.analytics_profile) ?? d.profiles[0] ?? null;
      setProfile(p);
      if (!name) { setName(`${d.manufacturer} ${d.model}`.trim()); setId(slugId(`${d.model}-${d.serial.slice(-4)}`)); }
    } catch (e) {
      setErr(e instanceof ApiError && e.status === 401 ? 'The camera refused the username or password.' : (e as Error).message);
    }
    setBusy('');
  };

  const save = async () => {
    if (!pos) { setErr('Click the map to place the camera.'); return; }
    const w = profile?.width || 1280, h = profile?.height || 720;
    const body: CameraInput = {
      id, floor_id: floorId, name, vendor: device?.manufacturer, model: device?.model,
      stream_url: simulated || !profile ? '' : stripUserInfo(profile.stream_uri),
      analytics_fps: fps, max_range_m: range, simulated,
      pose: { x: pos[0], y: pos[1], ...pose, image_w: w, image_h: h },
    };
    if (!simulated && username) { body.username = username; body.password = password; }
    setBusy('Saving…'); setErr('');
    try {
      const c = await api.send<Camera>('POST', '/v1/cameras', body);
      setPassword(''); // never kept once used
      await qc.invalidateQueries();
      nav(`/cameras/${enc(c.id)}`);
    } catch (e) { setErr((e as Error).message); }
    setBusy('');
  };

  const f = useFloor(floorId || undefined).data;
  const cov = useCoverage(floorId || undefined).data ?? null;
  const pl = placementOf(f);
  const layers = useMemo(() => (f ? floorLayers({ pl, floor: f, coverage: cov, show: { plan: true, heat: false, quality: false, fov: true, blind: false, zones: true }, pin: pos }) : []), [f, cov, pl, pos]);

  return (
    <div className="split">
      <aside className="panel" style={{ paddingLeft: 12, width: 400 }}>
        <section className="card">
          <h2>1. Find the camera</h2>
          <div className="row"><button onClick={() => void discover()} disabled={!!busy}>Discover (WS-Discovery)</button></div>
          {found && (
            <>
              {!found.length && <p className="muted">{note || 'No cameras answered.'}</p>}
              <ul className="covzones">
                {found.map((d) => (
                  <li key={d.endpoint_ref}>
                    <span>{d.name || d.hardware || d.endpoint_ref}</span>
                    <button className="link" onClick={() => setAddress(d.xaddrs[0] ?? '')}>Use</button>
                  </li>
                ))}
              </ul>
            </>
          )}
          <form onSubmit={(e) => { e.preventDefault(); void probe(); }} autoComplete="off">
            <label className="stack">Address (host[:port] or URL) <input required value={address} onChange={(e) => setAddress(e.target.value)} placeholder="192.168.1.64" /></label>
            <div className="grid2">
              <label>Username <input value={username} onChange={(e) => setUsername(e.target.value)} autoComplete="off" /></label>
              <label>Password <input type="password" value={password} onChange={(e) => setPassword(e.target.value)} autoComplete="new-password" /></label>
            </div>
            <p className="muted">The password is sent to the camera and stored sealed; it is never shown again.</p>
            <button type="submit" disabled={!!busy}>Probe</button>
          </form>
          {device && (
            <div style={{ marginTop: 8 }}>
              <div className="kv"><span>Device</span><b>{device.manufacturer} {device.model}</b></div>
              <div className="kv"><span>Firmware</span><b>{device.firmware}</b></div>
              <div className="kv"><span>Clock offset</span><b>{fmt(device.clock_offset_s, 1)} s</b></div>
              <label className="stack">Analytics stream
                <select value={profile?.token ?? ''} onChange={(e) => setProfile(device.profiles.find((p) => p.token === e.target.value) ?? null)}>
                  {device.profiles.map((p) => <option key={p.token} value={p.token} disabled={!!p.error}>{p.name}: {p.width}×{p.height} {p.encoding} {fmt(p.fps, 0)} fps{p.error ? ' (unavailable)' : ''}</option>)}
                </select>
              </label>
            </div>
          )}
          <label className="check"><input type="checkbox" checked={simulated} onChange={(e) => setSimulated(e.target.checked)} /> Simulated camera (no stream)</label>
        </section>
        <section className="card">
          <h2>2. Describe and place it</h2>
          <label className="stack">Name <input required value={name} onChange={(e) => { setName(e.target.value); if (!id) setId(slugId(e.target.value)); }} /></label>
          <label className="stack">Id <input required pattern="[A-Za-z0-9_-]{1,64}" value={id} onChange={(e) => setId(e.target.value)} /></label>
          <label className="stack">Floor
            <select value={floorId} onChange={(e) => { setFloorId(e.target.value); setPos(null); }}>
              {refs.map((r) => <option key={r.id} value={r.id}>{r.buildingName} › {r.name}</option>)}
            </select>
          </label>
          <div className="kv"><span>Position</span><b>{pos ? `(${fmt(pos[0])} m, ${fmt(pos[1])} m)` : 'click the map'}</b></div>
          <div className="grid2">
            <label>Mount height (m) <input type="number" step="0.1" min="0.5" value={pose.height_m} onChange={(e) => setPose({ ...pose, height_m: Number(e.target.value) })} /></label>
            <label>Heading (° from +x) <input type="number" step="1" value={pose.yaw_deg} onChange={(e) => setPose({ ...pose, yaw_deg: Number(e.target.value) })} /></label>
            <label>Tilt down (°) <input type="number" step="1" min="0" max="90" value={pose.tilt_deg} onChange={(e) => setPose({ ...pose, tilt_deg: Number(e.target.value) })} /></label>
            <label>Horizontal FOV (°) <input type="number" step="1" min="10" max="179" value={pose.hfov_deg} onChange={(e) => setPose({ ...pose, hfov_deg: Number(e.target.value) })} /></label>
            <label>Range (m) <input type="number" step="1" min="1" value={range} onChange={(e) => setRange(Number(e.target.value))} /></label>
            <label>Analytics fps <input type="number" step="1" min="1" max="30" value={fps} onChange={(e) => setFps(Number(e.target.value))} /></label>
          </div>
          <p className="muted">The pose gives a first field of view; calibrate from point pairs afterwards for accuracy.</p>
          <div className="row">
            <button className="primary" onClick={() => void save()} disabled={!!busy || !id || !floorId || (!simulated && !profile)}>Add camera</button>
            <span className="muted" role="status">{busy}</span>
          </div>
          {err && <p className="msg"><span style={{ color: '#dc3c3d' }} aria-hidden="true">■</span> {err}</p>}
        </section>
      </aside>
      <div className="mapcol">
        {f ? (
          <MapView layers={layers} box={lngLatBox(pl, f.origin_x, f.origin_y, f.width_m, f.height_m)} fitKey={f.id} label={`Place the camera on ${f.name}: click its position`}
            cursor="crosshair"
            onClick={(p) => { const [x, y] = fromLngLat(pl, p.lngLat[0], p.lngLat[1]); setPos([Math.round(x * 100) / 100, Math.round(y * 100) / 100]); }} />
        ) : <p className="muted">Choose a floor.</p>}
      </div>
    </div>
  );
}
