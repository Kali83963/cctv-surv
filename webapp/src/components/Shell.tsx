// The shell (REQ-018-1): top bar with tenant, site switcher, user and sign-out; left navigation
// with the items the user's permissions allow.
import { NavLink, Outlet, useLocation, Navigate } from 'react-router';
import { useMe } from '../auth/me';
import { useSite } from '../auth/site';
import { canOpen, home, visibleNav } from '../auth/nav';

export function Shell() {
  const { me, setTenant } = useMe();
  const { sites, site, setSite } = useSite();
  const nav = visibleNav(me.permissions);
  return (
    <div className="shell">
      <header className="topbar">
        <span className="brand">Campus Vision</span>
        <TenantBadge />
        {me.tenants && me.tenants.length > 0 && (
          <label className="inline">
            <span className="sr">Act in tenant</span>
            <select
              aria-label="Act in tenant"
              value={me.tenant?.id ?? ''}
              onChange={(e) => {
                const own = me.acting_from !== undefined ? me.acting_from : me.tenant?.id;
                setTenant(e.target.value === own ? null : e.target.value);
              }}
            >
              {me.tenants.map((t) => (
                <option key={t.id} value={t.id} disabled={!!t.disabled_at}>
                  {t.name}{t.disabled_at ? ' (disabled)' : ''}
                </option>
              ))}
            </select>
          </label>
        )}
        {sites.length > 0 && (
          <label className="inline">
            Site{' '}
            <select value={site?.id ?? ''} onChange={(e) => setSite(e.target.value)}>
              {sites.map((s) => <option key={s.id} value={s.id}>{s.name}</option>)}
            </select>
          </label>
        )}
        <User />
      </header>
      <div className="body">
        <nav className="sidenav" aria-label="Sections">
          {nav.map((n) => (
            <NavLink key={n.path} to={n.path} className={({ isActive }) => (isActive ? 'on' : '')}>{n.label}</NavLink>
          ))}
          <a href="/classic/" className="classic">Classic UI</a>
        </nav>
        <main className="content">
          <Guarded />
        </main>
      </div>
    </div>
  );
}

function TenantBadge() {
  const { me } = useMe();
  if (!me.tenant) return <span className="muted">No tenant</span>;
  return (
    <span className="tenant" title={me.tenant.timezone}>
      {me.tenant.name}
      {me.acting_from !== undefined && <span className="muted"> · acting as platform admin</span>}
    </span>
  );
}

function User() {
  const { me } = useMe();
  if (me.auth_mode === 'off') {
    return <span className="user warn" title="The API is open: AUTH_MODE=off is for tests and tools only">▲ Sign-in off (development)</span>;
  }
  return (
    <span className="user">
      <span title={me.username}>{me.name || me.username}</span>
      <span className="muted">{me.roles.length ? me.roles.join(', ') : 'no role'}</span>
      <form method="post" action="/auth/logout"><button type="submit">Sign out</button></form>
    </span>
  );
}

/** The routed page, or a refusal when the user lacks its permission (REQ-018-1). */
function Guarded() {
  const { me } = useMe();
  const loc = useLocation();
  if (loc.pathname === '/') return <Navigate to={home(me.permissions)} replace />;
  if (!canOpen(loc.pathname, me.permissions)) {
    return (
      <div className="page">
        <h1>Not available</h1>
        <p>Your roles ({me.roles.join(', ') || 'none'}) do not include this page.</p>
      </div>
    );
  }
  return <Outlet />;
}
