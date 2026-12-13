// Navigation and route permissions (REQ-018-1). Hiding is a convenience: the gateway enforces
// every permission itself (SPEC-013).
import type { Permission } from '../api/types';

export interface NavItem {
  path: string;
  label: string;
  /** The item shows when the user holds any of these. */
  anyOf: Permission[];
}

export const NAV: NavItem[] = [
  { path: '/campus', label: 'Campus', anyOf: ['aggregates:read'] },
  { path: '/floors', label: 'Floors', anyOf: ['aggregates:read'] },
  { path: '/cameras', label: 'Cameras', anyOf: ['aggregates:read'] },
  { path: '/footage', label: 'Footage', anyOf: ['video:view'] },
  { path: '/analytics', label: 'Analytics', anyOf: ['aggregates:read'] },
  { path: '/admin', label: 'Admin', anyOf: ['config:write', 'audit:read', 'tenants:admin'] },
];

/** Routes deeper than the navigation that need more than their section. */
export const ROUTE_PERMS: { prefix: string; anyOf: Permission[] }[] = [
  { prefix: '/cameras/new', anyOf: ['config:write'] },
  { prefix: '/calibrate', anyOf: ['config:write'] },
  { prefix: '/editor', anyOf: ['config:write'] },
  { prefix: '/admin/audit', anyOf: ['audit:read'] },
  { prefix: '/admin/tenants', anyOf: ['tenants:admin'] },
  { prefix: '/admin/sites', anyOf: ['config:write'] },
];

export const hasAny = (perms: readonly string[], anyOf: readonly Permission[]) => anyOf.some((p) => perms.includes(p));

export function visibleNav(perms: readonly string[]): NavItem[] {
  return NAV.filter((n) => hasAny(perms, n.anyOf));
}

/** Whether a path may be shown: its section's and any deeper route's permissions. */
export function canOpen(path: string, perms: readonly string[]): boolean {
  const sect = NAV.find((n) => path === n.path || path.startsWith(n.path + '/'));
  if (sect && !hasAny(perms, sect.anyOf)) return false;
  for (const r of ROUTE_PERMS) {
    if ((path === r.prefix || path.startsWith(r.prefix + '/')) && !hasAny(perms, r.anyOf)) return false;
  }
  return true;
}

/** Where a signed-in user lands: the first section they can open. */
export function home(perms: readonly string[]): string {
  const v = visibleNav(perms);
  if (v.some((n) => n.path === '/floors')) return '/floors';
  return v[0]?.path ?? '/no-access';
}
