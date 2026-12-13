// Single-series line chart: 2 px line, recessive grid, crosshair readout and a table view
// (REQ-018-3, REQ-018-10). One series, so the card title names it and there is no legend box.
import { useRef, useState } from 'react';
import type { SeriesPoint } from '../api/types';
import { fmt, niceMax } from '../lib/format';
import { ACCENT } from '../lib/palette';

export function LineChart({ points, unit, label, marker }: { points: SeriesPoint[]; unit: string; label: string; marker?: number | null }) {
  const svg = useRef<SVGSVGElement>(null);
  const [hover, setHover] = useState<number | null>(null);
  if (!points.length) return <p className="muted">No data in this range.</p>;
  const W = 320, H = 160, m = { l: 34, r: 8, t: 22, b: 20 };
  const ts = points.map((p) => new Date(p.t).getTime());
  const t0 = ts[0], t1 = ts[ts.length - 1] > t0 ? ts[ts.length - 1] : t0 + 1;
  const vmax = niceMax(Math.max(...points.map((p) => p.value), 1));
  const x = (t: number) => m.l + ((t - t0) / Math.max(1, t1 - t0)) * (W - m.l - m.r);
  const y = (v: number) => H - m.b - (v / vmax) * (H - m.t - m.b);
  const d = points.map((p, i) => `${i ? 'L' : 'M'}${x(ts[i]).toFixed(1)},${y(p.value).toFixed(1)}`).join('');
  const tl = (t: number) => new Date(t).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  const shown = hover ?? marker ?? null;
  const onMove = (e: React.MouseEvent) => {
    const r = svg.current!.getBoundingClientRect();
    const px = ((e.clientX - r.left) / r.width) * W;
    let best = 0, bd = Infinity;
    ts.forEach((t, i) => { const dd = Math.abs(x(t) - px); if (dd < bd) { bd = dd; best = i; } });
    setHover(best);
  };
  return (
    <div className="chart">
      <svg ref={svg} viewBox={`0 0 ${W} ${H}`} role="img" aria-label={label}>
        {[0, 0.5, 1].map((f) => (
          <g key={f}>
            <line className="axis" x1={m.l} x2={W - m.r} y1={y(vmax * f)} y2={y(vmax * f)} />
            <text x={m.l - 4} y={y(vmax * f) + 3} textAnchor="end">{fmt(vmax * f, 0)}</text>
          </g>
        ))}
        <text x={m.l} y={H - 4}>{tl(t0)}</text>
        <text x={W - m.r} y={H - 4} textAnchor="end">{tl(t1)}</text>
        <path d={d} fill="none" stroke={ACCENT} strokeWidth={2} strokeLinejoin="round" strokeLinecap="round" />
        {shown != null && points[shown] && (
          <>
            <line className="axis" x1={x(ts[shown])} x2={x(ts[shown])} y1={m.t} y2={H - m.b} />
            <circle cx={x(ts[shown])} cy={y(points[shown].value)} r={4} fill={ACCENT} stroke="#fff" strokeWidth={2} />
            <text x={m.l} y={12} className="readout">
              {new Date(points[shown].t).toLocaleString()}: {fmt(points[shown].value)} {unit}
            </text>
          </>
        )}
        <rect x={m.l} y={0} width={W - m.l - m.r} height={H} fill="transparent" onMouseMove={onMove} onMouseLeave={() => setHover(null)} />
      </svg>
      <details>
        <summary>Table view</summary>
        <div className="tablewrap">
          <table>
            <thead><tr><th>Time</th><th>{unit}</th></tr></thead>
            <tbody>
              {points.map((p) => <tr key={p.t}><td>{new Date(p.t).toLocaleString()}</td><td>{fmt(p.value)}</td></tr>)}
            </tbody>
          </table>
        </div>
      </details>
    </div>
  );
}
