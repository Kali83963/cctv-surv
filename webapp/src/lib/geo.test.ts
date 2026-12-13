// REQ-018-10: the WGS84 and site-metre transforms.
import { describe, expect, it } from 'vitest';
import { M_PER_DEG, NOMINAL, fromLngLat, lngLatBox, planBounds, rectBounds, toLngLat } from './geo';

describe('geo', () => {
  const ned: import('./geo').Placement = { lon: 67.1145, lat: 24.9332, rotation_deg: 17 };

  it('round-trips floor metres through WGS84 to within a millimetre', () => {
    for (const pl of [NOMINAL, ned]) {
      for (const [x, y] of [[0, 0], [12.5, -3], [-250, 480], [1000, 1000]]) {
        const [lon, lat] = toLngLat(pl, x, y);
        const [bx, by] = fromLngLat(pl, lon, lat);
        expect(bx).toBeCloseTo(x, 3);
        expect(by).toBeCloseTo(y, 3);
      }
    }
  });

  it('puts +y north and +x east without rotation', () => {
    const [lon, lat] = toLngLat(NOMINAL, 0, M_PER_DEG);
    expect(lon).toBeCloseTo(0, 9);
    expect(lat).toBeCloseTo(1, 9);
    const [lon2] = toLngLat({ lon: 0, lat: 60, rotation_deg: 0 }, M_PER_DEG / 2, 0);
    expect(lon2).toBeCloseTo(1, 6); // a degree of longitude is half as long at 60°
  });

  it('rotates counter-clockwise from east', () => {
    const pl = { lon: 0, lat: 0, rotation_deg: 90 };
    const [lon, lat] = toLngLat(pl, 100, 0); // +x points north
    expect(lon).toBeCloseTo(0, 9);
    expect(lat * M_PER_DEG).toBeCloseTo(100, 6);
  });

  it('gives bitmap corners in bottom-left, top-left, top-right, bottom-right order', () => {
    const b = rectBounds(NOMINAL, 0, 0, 10, 5);
    expect(b[0][1]).toBeLessThan(b[1][1]);
    expect(b[1][0]).toBeLessThan(b[2][0]);
    const box = lngLatBox(NOMINAL, 0, 0, 10, 5);
    expect(box[1][0] * M_PER_DEG).toBeCloseTo(10, 6);
  });

  it('maps a plan image through its pixel transform (row 0 at the top)', () => {
    // 100 × 50 px plan, 0.1 m/px, y flipped: (u, v) → (0.1u, 5 − 0.1v)
    const t = [0.1, 0, 0, 0, -0.1, 5];
    const [bl, tl] = planBounds(NOMINAL, t, 100, 50);
    expect(bl[1] * M_PER_DEG).toBeCloseTo(0, 6);
    expect(tl[1] * M_PER_DEG).toBeCloseTo(5, 6);
  });
});
