export const fmt = (v: number | null | undefined, d = 1): string =>
  v == null || Number.isNaN(v) ? '–' : Number(v).toFixed(d);

export function bytes(n: number | null | undefined): string {
  if (n == null) return '–';
  const u = ['B', 'kB', 'MB', 'GB', 'TB'];
  let i = 0;
  let v = n;
  while (v >= 1000 && i < u.length - 1) { v /= 1000; i++; }
  return `${v.toFixed(i ? 1 : 0)} ${u[i]}`;
}

export const dateTime = (s: string | number | Date) => new Date(s).toLocaleString();
export const time = (s: string | number | Date) => new Date(s).toLocaleTimeString();

/** A Date as the value of an <input type="datetime-local">. */
export function toLocalInput(d: Date): string {
  const p = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}`;
}

export function niceMax(v: number): number {
  const p = Math.pow(10, Math.floor(Math.log10(v)));
  return [1, 2, 2.5, 5, 10].map((k) => k * p).find((k) => k >= v)!;
}
