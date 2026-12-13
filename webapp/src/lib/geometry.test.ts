// REQ-018-6, REQ-018-10: editor geometry: snap, door cut, polygon checks.
import { describe, expect, it } from 'vitest';
import { cutDoor, geomPolys, inPolys, nextId, polygonProblems, ringArea, ringCentroid, snap, snapTargets, worstPoint } from './geometry';
import type { Wall } from '../api/types';

const id = (x: number, y: number): [number, number] => [x * 10, -y * 10]; // 10 px per metre, y up

describe('snap', () => {
  const walls: Wall[] = [[0, 0, 5, 0]];
  const targets = snapTargets(walls, [{ polygon: [[10, 10], [12, 10], [12, 12]] }]);

  it('snaps to a wall end within the pixel tolerance', () => {
    expect(snap([4.5, 0.3], id(4.5, 0.3), targets, id, 10, null, false)).toEqual({ p: [5, 0], snapped: true });
  });
  it('snaps to zone vertices', () => {
    expect(snap([11.8, 11.9], id(11.8, 11.9), targets, id, 10, null, false).p).toEqual([12, 12]);
  });
  it('skips the dragged point itself', () => {
    expect(snap([4.9, 0], id(4.9, 0), targets, id, 10, null, false, 'w0:1').snapped).toBe(false);
  });
  it('keeps 0° or 90° from the anchor with shift, rounded to mm', () => {
    expect(snap([3.1234, 0.8], id(3.1234, 0.8), [], id, 10, [0, 0.5], true).p).toEqual([3.123, 0.5]);
    expect(snap([0.6, 7], id(0.6, 7), [], id, 10, [0.5, 0], true).p).toEqual([0.5, 7]);
  });
});

describe('cutDoor', () => {
  it('cuts a centred gap leaving two pieces', () => {
    const r = cutDoor([0, 0, 10, 0], 0.5, 1);
    expect(r).toEqual({ pieces: [[0, 0, 4.5, 0], [5.5, 0, 10, 0]] });
  });
  it('leaves one piece at a wall end', () => {
    expect(cutDoor([0, 0, 10, 0], 0, 1)).toEqual({ pieces: [[0.5, 0, 10, 0]] });
  });
  it('refuses a door as wide as the wall, or no width', () => {
    expect('error' in cutDoor([0, 0, 1, 0], 0.5, 1)).toBe(true);
    expect('error' in cutDoor([0, 0, 10, 0], 0.5, 0)).toBe(true);
  });
});

describe('polygons', () => {
  it('measures area and centroid', () => {
    const sq: [number, number][] = [[0, 0], [4, 0], [4, 2], [0, 2]];
    expect(ringArea(sq)).toBe(8);
    expect(ringCentroid(sq)).toEqual([2, 1]);
    expect(ringCentroid([...sq, [0, 0]])).toEqual([2, 1]); // closed ring
  });
  it('finds problems: too few corners, no area, self-crossing', () => {
    expect(polygonProblems([[0, 0], [1, 1]])).toHaveLength(1);
    expect(polygonProblems([[0, 0], [1, 1], [2, 2]])[0]).toMatch(/no area/);
    expect(polygonProblems([[0, 0], [2, 2], [2, 0], [0, 2]])[0]).toMatch(/cross/);
    expect(polygonProblems([[0, 0], [2, 0], [2, 2], [0, 2]])).toEqual([]);
  });
  it('tests points inside polygons with holes', () => {
    const g = { type: 'Polygon' as const, coordinates: [[[0, 0], [10, 0], [10, 10], [0, 10], [0, 0]], [[4, 4], [6, 4], [6, 6], [4, 6], [4, 4]]] };
    const p = geomPolys(g);
    expect(inPolys(p, 1, 1)).toBe(true);
    expect(inPolys(p, 5, 5)).toBe(false);
    expect(inPolys(p, 11, 1)).toBe(false);
  });
  it('numbers new zones like the classic editor', () => {
    expect(nextId('zone', ['zone-1', 'zone-2'])).toEqual({ id: 'zone-3', n: 3 });
    expect(nextId('zone', ['zone-2'])).toEqual({ id: 'zone-3', n: 3 });
  });
  it('names the worst georeference point by leave-one-out', () => {
    expect(worstPoint({ rms_error_m: 0.5, without_rms_m: [0.4, 0.1, 0.45], idx: [0, 2, 5] })).toBe(2);
    expect(worstPoint({ rms_error_m: 0.01, without_rms_m: [0.4], idx: [0] })).toBe(-1);
  });
});
