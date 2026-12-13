// Admin (REQ-018-8): audit log with filters, tenants (platform admins), sites, buildings and
// floors, and a link to Keycloak for users.
import { useState } from 'react';
import { Link } from 'react-router';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { api, enc } from '../api/client';
import { useSites } from '../api/hooks';
import type { AuditRecord, Tenant } from '../api/types';
import { useMe } from '../auth/me';
import { dateTime } from '../lib/format';
import { STATUS } from '../lib/palette';

const KEYCLOAK = (import.meta.env.VITE_KEYCLOAK_ADMIN_URL as string | undefined) ?? 'http://localhost:8081/admin/campusvision/console/';

export default function Admin() {
  const { can } = useMe();
  return (
    <div className="page">
      <h1>Admin</h1>
      <div className="cards">
        {can('audit:read') && <section className="card"><h2>Audit log</h2><p>Who changed what, and every refused attempt.</p><Link to="/admin/audit">Open the audit log</Link></section>}
        {can('tenants:admin') && <section className="card"><h2>Tenants</h2><p>Organisations on this installation; each sees only its own data.</p><Link to="/admin/tenants">Manage tenants</Link></section>}
        {can('config:write') && <section className="card"><h2>Sites and buildings</h2><p>Sites, buildings and floors with their grids. Walls and zones are drawn in the floor editor.</p><Link to="/admin/sites">Manage sites</Link></section>}
        {can('config:write') && <section className="card"><h2>Users and roles</h2><p>Users, roles, sites (cv_scope) and tenant (cv_tenant) are kept in Keycloak.</p><a href={KEYCLOAK} target="_blank" rel="noreferrer">Open the Keycloak admin console</a></section>}
      </div>
    </div>
  );
}

const OUTCOME: Record<string, { color: string; icon: string; label: string }> = {
  ok: { ...STATUS.ok, label: 'OK' },
  denied: { ...STATUS.busy, label: 'Denied' },
  error: { ...STATUS.full, label: 'Error' },
};

export function AuditPage() {
  const [f, setF] = useState({ actor: '', action: '', days: '7', limit: '100' });
  const [applied, setApplied] = useState(f);
  const q = useQuery({
    queryKey: ['audit', applied],
    queryFn: () => {
      const p = new URLSearchParams({ limit: applied.limit, from: new Date(Date.now() - Number(applied.days) * 86400000).toISOString() });
      if (applied.actor) p.set('actor', applied.actor);
      if (applied.action) p.set('action', applied.action);
      return api.get<AuditRecord[]>(`/v1/audit?${p}`);
    },
  });
  return (
    <div className="page">
      <h1>Audit log</h1>
      <form className="filters" onSubmit={(e) => { e.preventDefault(); setApplied(f); }}>
        <label>Actor <input value={f.actor} onChange={(e) => setF({ ...f, actor: e.target.value })} placeholder="username or subject" /></label>
        <label>Action <input value={f.action} onChange={(e) => setF({ ...f, action: e.target.value })} placeholder="e.g. camera.upsert" /></label>
        <label>Last{' '}
          <select value={f.days} onChange={(e) => setF({ ...f, days: e.target.value })}>
            <option value="1">24 hours</option><option value="7">7 days</option><option value="30">30 days</option>
          </select>
        </label>
        <label>Rows <select value={f.limit} onChange={(e) => setF({ ...f, limit: e.target.value })}><option>100</option><option>500</option><option>1000</option></select></label>
        <button type="submit" className="primary">Apply</button>
      </form>
      {q.isError && <p>{(q.error as Error).message}</p>}
      {q.data && (
        <table className="list">
          <thead><tr><th>Time</th><th>Actor</th><th>Action</th><th>Resource</th><th>Outcome</th><th>Details</th></tr></thead>
          <tbody>
            {q.data.map((r) => {
              const o = OUTCOME[r.outcome] ?? { color: '#6b7280', icon: '○', label: r.outcome };
              return (
                <tr key={r.id}>
                  <td>{dateTime(r.ts)}</td>
                  <td>{r.actor_name || r.actor_sub}<div className="muted">{r.client_ip}</div></td>
                  <td>{r.action}</td>
                  <td>{r.resource}</td>
                  <td><span className="badge"><span style={{ color: o.color }} aria-hidden="true">{o.icon}</span> {o.label}</span></td>
                  <td className="muted">{r.details ? Object.entries(r.details).map(([k, v]) => `${k}: ${typeof v === 'object' ? JSON.stringify(v) : String(v)}`).join(' · ') : ''}</td>
                </tr>
              );
            })}
            {!q.data.length && <tr><td colSpan={6} className="muted">No records match.</td></tr>}
          </tbody>
        </table>
      )}
    </div>
  );
}

export function TenantsPage() {
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ['tenants'], queryFn: () => api.get<Tenant[]>('/v1/tenants') });
  const [edit, setEdit] = useState<{ id: string; name: string; timezone: string; disabled: boolean; isNew: boolean } | null>(null);
  const [msg, setMsg] = useState('');
  const save = async () => {
    if (!edit) return;
    try {
      await api.send('PUT', `/v1/tenants/${enc(edit.id)}`, { name: edit.name, timezone: edit.timezone, disabled: edit.disabled });
      setMsg(`Saved ${edit.id}.`);
      setEdit(null);
      await qc.invalidateQueries({ queryKey: ['tenants'] });
      await qc.invalidateQueries({ queryKey: ['me'] });
    } catch (e) { setMsg(`Not saved: ${(e as Error).message}`); }
  };
  return (
    <div className="page">
      <h1>Tenants</h1>
      <p className="muted">A tenant is an organisation; its users carry its id in the cv_tenant attribute in Keycloak.</p>
      {q.data && (
        <table className="list">
          <thead><tr><th>Id</th><th>Name</th><th>Time zone</th><th>Created</th><th>State</th><th /></tr></thead>
          <tbody>
            {q.data.map((t) => (
              <tr key={t.id}>
                <td>{t.id}</td><td>{t.name}</td><td>{t.timezone}</td><td>{dateTime(t.created_at)}</td>
                <td>{t.disabled_at ? <span className="badge"><span style={{ color: STATUS.full.color }} aria-hidden="true">■</span> Disabled</span> : <span className="badge"><span style={{ color: STATUS.ok.color }} aria-hidden="true">●</span> Active</span>}</td>
                <td><button onClick={() => setEdit({ id: t.id, name: t.name, timezone: t.timezone, disabled: !!t.disabled_at, isNew: false })}>Edit</button></td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <div className="row"><button onClick={() => setEdit({ id: '', name: '', timezone: 'Asia/Karachi', disabled: false, isNew: true })}>New tenant</button><span className="muted" role="status">{msg}</span></div>
      {edit && (
        <form className="card" style={{ maxWidth: 420, marginTop: 12 }} onSubmit={(e) => { e.preventDefault(); void save(); }}>
          <h2>{edit.isNew ? 'New tenant' : `Edit ${edit.id}`}</h2>
          {edit.isNew && <label className="stack">Id (lowercase letters, digits, hyphens) <input required pattern="[a-z0-9-]{1,32}" value={edit.id} onChange={(e) => setEdit({ ...edit, id: e.target.value })} /></label>}
          <label className="stack">Name <input required maxLength={200} value={edit.name} onChange={(e) => setEdit({ ...edit, name: e.target.value })} /></label>
          <label className="stack">Time zone (IANA) <input required value={edit.timezone} onChange={(e) => setEdit({ ...edit, timezone: e.target.value })} /></label>
          <label className="check"><input type="checkbox" checked={edit.disabled} onChange={(e) => setEdit({ ...edit, disabled: e.target.checked })} /> Disabled: its users are refused</label>
          <div className="row"><button type="submit" className="primary">Save</button><button type="button" onClick={() => setEdit(null)}>Cancel</button></div>
        </form>
      )}
    </div>
  );
}

type SiteForm = { kind: 'site'; id: string; name: string; timezone: string; isNew: boolean };
type BuildingForm = { kind: 'building'; id: string; site_id: string; name: string; isNew: boolean };
type FloorForm = { kind: 'floor'; id: string; building_id: string; name: string; level: number; origin_x: number; origin_y: number; width_m: number; height_m: number; cell_m: number; isNew: boolean };

export function SitesPage() {
  const qc = useQueryClient();
  const { me } = useMe();
  const sites = useSites();
  const [form, setForm] = useState<SiteForm | BuildingForm | FloorForm | null>(null);
  const [msg, setMsg] = useState('');
  const editFloor = async (id: string, building_id: string) => {
    try {
      const fl = await api.get<{ name: string; level: number; origin_x: number; origin_y: number; width_m: number; height_m: number; cell_m: number }>(`/v1/floors/${enc(id)}`);
      setForm({ kind: 'floor', id, building_id, name: fl.name, level: fl.level, origin_x: fl.origin_x, origin_y: fl.origin_y, width_m: fl.width_m, height_m: fl.height_m, cell_m: fl.cell_m, isNew: false });
    } catch (e) { setMsg((e as Error).message); }
  };
  const save = async () => {
    if (!form) return;
    try {
      if (form.kind === 'site') await api.send('PUT', `/v1/sites/${enc(form.id)}`, { name: form.name, timezone: form.timezone });
      if (form.kind === 'building') await api.send('PUT', `/v1/buildings/${enc(form.id)}`, { site_id: form.site_id, name: form.name });
      if (form.kind === 'floor') {
        const { kind: _k, id, isNew: _n, ...body } = form;
        await api.send('PUT', `/v1/floors/${enc(id)}`, body);
      }
      setMsg(`Saved ${form.kind} ${form.id}.`);
      setForm(null);
      await qc.invalidateQueries();
    } catch (e) { setMsg(`Not saved: ${(e as Error).message}`); }
  };
  const num = (v: string) => Number(v);
  return (
    <div className="page">
      <h1>Sites and buildings</h1>
      {!me.scope.includes('*') && <p className="muted">Creating a site needs scope * (all sites); you can edit the buildings and floors in your scope.</p>}
      {(sites.data ?? []).map((s) => (
        <section className="card" key={s.id} style={{ marginBottom: 12 }}>
          <h2>{s.name} <span className="muted">{s.id} · {s.timezone}</span> <button className="link" onClick={() => setForm({ kind: 'site', id: s.id, name: s.name, timezone: s.timezone, isNew: false })}>Edit</button></h2>
          <table className="list">
            <thead><tr><th>Building</th><th>Floors</th><th /></tr></thead>
            <tbody>
              {s.buildings.map((b) => (
                <tr key={b.id}>
                  <td>{b.name}<div className="muted">{b.id}</div></td>
                  <td>
                    {b.floors.map((f) => (
                      <div key={f.id}>
                        {f.name} <span className="muted">level {f.level}</span>{' '}
                        <button className="link" onClick={() => void editFloor(f.id, b.id)}>Grid</button>
                        <Link to={`/editor/${enc(f.id)}`}>Walls and zones</Link>
                      </div>
                    ))}
                  </td>
                  <td>
                    <button className="link" onClick={() => setForm({ kind: 'building', id: b.id, site_id: s.id, name: b.name, isNew: false })}>Rename</button>
                    <button className="link" onClick={() => setForm({ kind: 'floor', id: '', building_id: b.id, name: '', level: b.floors.length, origin_x: 0, origin_y: 0, width_m: 40, height_m: 30, cell_m: 0.5, isNew: true })}>Add floor</button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
          <div className="row"><button onClick={() => setForm({ kind: 'building', id: '', site_id: s.id, name: '', isNew: true })}>Add building</button></div>
        </section>
      ))}
      <div className="row">
        {me.scope.includes('*') && <button onClick={() => setForm({ kind: 'site', id: '', name: '', timezone: 'Asia/Karachi', isNew: true })}>New site</button>}
        <span className="muted" role="status">{msg}</span>
      </div>
      {form && (
        <form className="card" style={{ maxWidth: 480, marginTop: 12 }} onSubmit={(e) => { e.preventDefault(); void save(); }}>
          <h2>{form.isNew ? `New ${form.kind}` : `Edit ${form.kind} ${form.id}`}</h2>
          {form.isNew && <label className="stack">Id (lowercase letters, digits, hyphens) <input required pattern="[a-z0-9-]{1,64}" value={form.id} onChange={(e) => setForm({ ...form, id: e.target.value })} /></label>}
          <label className="stack">Name <input required maxLength={200} value={form.name} onChange={(e) => setForm({ ...form, name: e.target.value })} /></label>
          {form.kind === 'site' && <label className="stack">Time zone (IANA) <input required value={form.timezone} onChange={(e) => setForm({ ...form, timezone: e.target.value })} /></label>}
          {form.kind === 'floor' && (
            <>
              <div className="grid2">
                <label>Level <input type="number" value={form.level} onChange={(e) => setForm({ ...form, level: num(e.target.value) })} /></label>
                <label>Cell (m) <input type="number" step="0.1" min="0.1" value={form.cell_m} onChange={(e) => setForm({ ...form, cell_m: num(e.target.value) })} /></label>
                <label>Origin x (m) <input type="number" step="0.1" value={form.origin_x} onChange={(e) => setForm({ ...form, origin_x: num(e.target.value) })} /></label>
                <label>Origin y (m) <input type="number" step="0.1" value={form.origin_y} onChange={(e) => setForm({ ...form, origin_y: num(e.target.value) })} /></label>
                <label>Width (m) <input type="number" step="0.1" min="1" value={form.width_m} onChange={(e) => setForm({ ...form, width_m: num(e.target.value) })} /></label>
                <label>Depth (m) <input type="number" step="0.1" min="1" value={form.height_m} onChange={(e) => setForm({ ...form, height_m: num(e.target.value) })} /></label>
              </div>
              <p className="muted">A grid change recomputes camera views and keeps history in the old cells.</p>
            </>
          )}
          <div className="row"><button type="submit" className="primary">Save</button><button type="button" onClick={() => setForm(null)}>Cancel</button></div>
        </form>
      )}
    </div>
  );
}
