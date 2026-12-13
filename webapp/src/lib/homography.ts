// Homography helpers (row-major 3×3, image px → floor m), as in the classic studio (SPEC-012).

export type H = number[];

export function apply(h: H, x: number, y: number): [number, number, number] {
  return [h[0] * x + h[1] * y + h[2], h[3] * x + h[4] * y + h[5], h[6] * x + h[7] * y + h[8]];
}

export function project(h: H, x: number, y: number): { x: number; y: number } | null {
  const [X, Y, W] = apply(h, x, y);
  return Math.abs(W) < 1e-12 ? null : { x: X / W, y: Y / W };
}

export function invert(h: H): H | null {
  const [a, b, c, d, e, f, g, hh, i] = h;
  const A = e * i - f * hh, B = -(d * i - f * g), C = d * hh - e * g;
  const det = a * A + b * B + c * C;
  if (Math.abs(det) < 1e-18) return null;
  const D = -(b * i - c * hh), E = a * i - c * g, F = -(a * hh - b * g);
  const G = b * f - c * e, Hh = -(a * f - c * d), I = a * e - b * d;
  return [A, D, G, B, E, Hh, C, F, I].map((v) => v / det);
}

/** Leave-one-out outliers: when the fit is poor (RMS ≥ 0.3 m, ≥ 5 pairs), the pairs whose
 * removal at least halves the RMS of the rest (REQ-012-2). */
export function outliers(fit: { rms_error_m: number; without_rms_m: number[] | null } | null): Set<number> {
  const without = fit?.without_rms_m ?? [];
  if (!fit || without.length < 5 || fit.rms_error_m < 0.3) return new Set();
  return new Set(without.flatMap((r, i) => (r >= 0 && r < fit.rms_error_m / 2 ? [i] : [])));
}
