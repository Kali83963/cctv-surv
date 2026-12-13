// REQ-018-10: heatmap binning, live average and history scale, as in the classic map.
import { describe, expect, it } from 'vitest';
import { LIVE_ALPHA, cellAt, heatRaster, liveUpdate, pickStep, rasterize, scaleMax } from './heat';
import { RAMP, hexRGB } from './palette';

describe('heat', () => {
  it('picks about 150 buckets snapped to a round step', () => {
    expect(pickStep(15 * 60e3)).toBe(10);
    expect(pickStep(60 * 60e3)).toBe(30);
    expect(pickStep(24 * 3600e3)).toBe(600);
    expect(pickStep(7 * 86400e3)).toBe(7200);
    expect(pickStep(1e12)).toBe(86400);
  });

  it('averages live frames with a 30 s exponential and drops tiny cells', () => {
    let h = liveUpdate(new Map(), [[1, 2, 3]]);
    expect(h.get('1,2')).toBeCloseTo(3 * LIVE_ALPHA);
    h = liveUpdate(h, []);
    expect(h.get('1,2')).toBeCloseTo(3 * LIVE_ALPHA * (1 - LIVE_ALPHA));
    for (let i = 0; i < 300; i++) h = liveUpdate(h, []);
    expect(h.has('1,2')).toBe(false);
  });

  it('scales history to the 98th percentile', () => {
    const v = Array.from({ length: 100 }, (_, i) => i + 1);
    v[99] = 10000;
    expect(scaleMax(v)).toBe(98);
    expect(scaleMax([])).toBe(1);
    expect(scaleMax([0])).toBeGreaterThan(0);
  });

  it('bins cells into an image with row 0 at the top', () => {
    const r = rasterize(3, 2, [[0, 0, 'a'], [2, 1, 'b'], [5, 5, 'x']], (v) => (v === 'a' ? '#ff0000' : v === 'b' ? '#0000ff' : null));
    const px = (ix: number, row: number) => Array.from(r.data.slice((row * 3 + ix) * 4, (row * 3 + ix) * 4 + 4));
    expect(px(0, 1)).toEqual([255, 0, 0, 255]); // iy 0 is the bottom row
    expect(px(2, 0)).toEqual([0, 0, 255, 255]);
    expect(px(1, 0)).toEqual([0, 0, 0, 0]);
  });

  it('colours heat on the ramp and skips cells under 2 %', () => {
    const r = heatRaster(2, 1, new Map([['0,0', 10], ['1,0', 0.1]]), 10);
    expect(Array.from(r.data.slice(0, 3))).toEqual(hexRGB(RAMP[RAMP.length - 1]));
    expect(r.data[7]).toBe(0);
  });

  it('finds the cell under a point', () => {
    expect(cellAt(10, 20, 0.5, 10.74, 21.01)).toEqual([1, 2]);
  });
});
