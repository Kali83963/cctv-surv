// REQ-018-1: navigation and route guards per permission.
import { describe, expect, it } from 'vitest';
import { render, screen } from '@testing-library/react';
import { MemoryRouter, Route, Routes } from 'react-router';
import { canOpen, home, visibleNav } from './nav';
import { StaticMe } from './me';
import { Shell } from '../components/Shell';
import type { Me, Permission } from '../api/types';

const VIEWER: Permission[] = ['authenticated', 'aggregates:read'];
const OPERATOR: Permission[] = [...VIEWER, 'live:read', 'video:view'];
const ADMIN: Permission[] = [...OPERATOR, 'config:write', 'audit:read'];
const PLATFORM: Permission[] = [...ADMIN, 'tenants:admin'];

describe('navigation', () => {
  it('shows each item only with its permission', () => {
    expect(visibleNav(VIEWER).map((n) => n.label)).toEqual(['Campus', 'Floors', 'Cameras', 'Analytics']);
    expect(visibleNav(OPERATOR).map((n) => n.label)).toContain('Footage');
    expect(visibleNav(ADMIN).map((n) => n.label)).toContain('Admin');
    expect(visibleNav(['authenticated'])).toEqual([]);
  });

  it('guards deeper routes', () => {
    expect(canOpen('/floors/x', VIEWER)).toBe(true);
    expect(canOpen('/editor/x', VIEWER)).toBe(false);
    expect(canOpen('/calibrate/cam', OPERATOR)).toBe(false);
    expect(canOpen('/cameras/new', ADMIN)).toBe(true);
    expect(canOpen('/cameras/cam-1', VIEWER)).toBe(true);
    expect(canOpen('/admin/tenants', ADMIN)).toBe(false);
    expect(canOpen('/admin/tenants', PLATFORM)).toBe(true);
    expect(canOpen('/admin/audit', ADMIN)).toBe(true);
    expect(canOpen('/footage', VIEWER)).toBe(false);
  });

  it('lands on floors, or the first section allowed', () => {
    expect(home(VIEWER)).toBe('/floors');
    expect(home(['authenticated'])).toBe('/no-access');
  });
});

function me(perms: Permission[]): Me {
  return {
    subject: 's', username: 'u', name: 'User', roles: ['viewer'], permissions: perms, scope: ['*'], method: 'session',
    auth_mode: 'oidc', tenant: { id: 'ned', name: 'NED University', timezone: 'Asia/Karachi' },
  };
}

function at(path: string, perms: Permission[]) {
  return render(
    <StaticMe me={me(perms)}>
      <MemoryRouter initialEntries={[path]}>
        <Routes>
          <Route element={<Shell />}>
            <Route path="/editor/:id" element={<p>EDITOR</p>} />
            <Route path="/floors" element={<p>FLOORS</p>} />
          </Route>
        </Routes>
      </MemoryRouter>
    </StaticMe>,
  );
}

describe('shell', () => {
  it('refuses a page without its permission, and shows the tenant', () => {
    at('/editor/f1', VIEWER);
    expect(screen.queryByText('EDITOR')).toBeNull();
    expect(screen.getByText('Not available')).toBeTruthy();
    expect(screen.getByText('NED University')).toBeTruthy();
    expect(screen.queryByRole('link', { name: 'Admin' })).toBeNull();
  });
  it('renders the page with its permission', () => {
    at('/editor/f1', ADMIN);
    expect(screen.getByText('EDITOR')).toBeTruthy();
    expect(screen.getByRole('link', { name: 'Admin' })).toBeTruthy();
  });
});
