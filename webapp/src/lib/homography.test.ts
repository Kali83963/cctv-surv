import { describe, expect, it } from 'vitest';
import { invert, outliers, project } from './homography';

describe('homography', () => { // REQ-018-5
  it('inverts and projects', () => {
    const h = [2, 0.1, 3, 0.2, 1.5, -1, 0.001, 0.002, 1];
    const inv = invert(h)!;
    const p = project(h, 10, 20)!;
    const back = project(inv, p.x, p.y)!;
    expect(back.x).toBeCloseTo(10, 9);
    expect(back.y).toBeCloseTo(20, 9);
    expect(invert([0, 0, 0, 0, 0, 0, 0, 0, 0])).toBeNull();
  });
  it('flags pairs whose removal halves a poor fit', () => {
    expect([...outliers({ rms_error_m: 0.6, without_rms_m: [0.55, 0.2, 0.58, 0.6, 0.57] })]).toEqual([1]);
    expect(outliers({ rms_error_m: 0.2, without_rms_m: [0.05, 0.2, 0.2, 0.2, 0.2] }).size).toBe(0);
    expect(outliers({ rms_error_m: 0.6, without_rms_m: [0.1, 0.2, 0.2, 0.2] }).size).toBe(0);
  });
});
