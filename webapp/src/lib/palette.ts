// Project palette (SPEC-006, SPEC-015): one sequential hue for magnitude, reserved status hues
// that always come with an icon and a label, never colour alone (REQ-018-10).

/** Sequential single-hue ramp (blue 100 → 700): light = low, dark = high. */
export const RAMP = ['#cce3fd', '#b6d5f8', '#9dc8f7', '#84b9f3', '#6aabf1', '#519ced', '#338ced',
  '#257de0', '#2370cd', '#1b64be', '#1757ac', '#0f4a96', '#0e3d7e'];

export const ACCENT = '#257de0';
export const ACCENT_DARK = '#0e3d7e';
export const INK = '#191919';
export const WALL = '#2b2b2b';
export const NEUTRAL = '#6b7280';

export interface StatusStyle { color: string; icon: string; label: string; shape?: 'circle' | 'triangle' | 'square' }

/** Zone fill state. */
export const STATUS: Record<'ok' | 'busy' | 'full', StatusStyle> = {
  ok: { color: '#0aac23', icon: '●', label: 'OK' },
  busy: { color: '#fbb315', icon: '▲', label: 'Busy' },
  full: { color: '#dc3c3d', icon: '■', label: 'Full' },
};

/** Problem markers in editors. */
export const WARN: StatusStyle = { color: '#fbb315', icon: '▲', label: 'Warning' };
export const CRIT: StatusStyle = { color: '#dc3c3d', icon: '■', label: 'Problem' };

/** Camera stream health (REQ-009-5): each state has its own shape as well as hue. */
export const CAM_STATUS: Record<string, StatusStyle> = {
  online: { color: '#0aac23', icon: '●', shape: 'circle', label: 'Online' },
  connecting: { color: '#fbb315', icon: '▲', shape: 'triangle', label: 'Connecting' },
  offline: { color: '#dc3c3d', icon: '■', shape: 'square', label: 'Offline' },
};

/** Recording status (SPEC-014 REQ-014-6). */
export const REC_STATUS: Record<string, StatusStyle> = {
  recording: { color: '#0aac23', icon: '●', label: 'Recording' },
  idle: { color: NEUTRAL, icon: '○', label: 'Not recording (outside schedule)' },
  stalled: { color: '#fbb315', icon: '▲', label: 'Recording stalled' },
  error: { color: '#dc3c3d', icon: '■', label: 'Recording error' },
  off: { color: NEUTRAL, icon: '○', label: 'Recording off' },
};

/** Detection quality (SPEC-015 REQ-015-9): violet, darker = a taller person in the image. */
export const QUALITY: Record<'good' | 'fair' | 'poor', { color: string; label: string }> = {
  good: { color: '#4b2fa8', label: 'Good' },
  fair: { color: '#9580dc', label: 'Fair' },
  poor: { color: '#d6ccf4', label: 'Poor' },
};

/** Calibration fit grade (SPEC-012). */
export const FIT_GRADES: (StatusStyle & { max: number })[] = [
  { max: 0.3, color: '#0aac23', icon: '●', label: 'Good' },
  { max: 0.5, color: '#fbb315', icon: '▲', label: 'Acceptable' },
  { max: Infinity, color: '#dc3c3d', icon: '■', label: 'Poor' },
];
export const fitGrade = (rms: number) => FIT_GRADES.find((g) => rms < g.max)!;

export function rampColor(t: number): string {
  return RAMP[Math.round(Math.max(0, Math.min(1, t)) * (RAMP.length - 1))];
}

/** Zone state from percent of capacity: > 90 full, ≥ 70 busy. */
export function zoneState(pct: number): StatusStyle {
  return pct > 90 ? STATUS.full : pct >= 70 ? STATUS.busy : STATUS.ok;
}

export function hexRGB(hex: string): [number, number, number] {
  const n = parseInt(hex.slice(1), 16);
  return [(n >> 16) & 255, (n >> 8) & 255, n & 255];
}

export function camStatus(c: { simulated: boolean; health?: { status: string } }): StatusStyle | null {
  return c.simulated ? null : CAM_STATUS[c.health?.status ?? ''] ?? null;
}

export function recStatus(c: { simulated: boolean; recording: { status: string } | null }): StatusStyle | null {
  return c.simulated || !c.recording ? null : REC_STATUS[c.recording.status] ?? null;
}
