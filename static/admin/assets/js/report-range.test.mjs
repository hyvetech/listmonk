import { test, expect } from 'bun:test';
import { presetRange, withRange } from './report-range.js';

test('presetRange: days, hours and short months', () => {
  const now = new Date(2026, 2, 31, 12, 0); // 31 Mar 2026, local
  expect(presetRange(7, 'day', now)).toEqual(['2026-03-24T12:00', '2026-03-31T12:00']);
  expect(presetRange(24, 'hour', now)[0]).toBe('2026-03-30T12:00');
  // A month before 31 March is 28 February.
  expect(presetRange(1, 'month', now)[0]).toBe('2026-02-28T12:00');
});

test('withRange keeps rangeLabel live', () => {
  const c = withRange({ x: 1 }, '2026-01-01T00:00', '2026-01-02T00:00');
  expect(c.x).toBe(1);
  expect(c.rangeLabel).toBe('2026-01-01 00:00 – 2026-01-02 00:00');
  c.from = '2026-01-05T10:00';
  expect(c.rangeLabel).toBe('2026-01-05 10:00 – 2026-01-02 00:00');
});
