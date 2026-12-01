import { test, expect } from 'bun:test';
import { parseStages, formatStages, duration } from './funnel-stages.js';

let k = 0;
const key = () => { k += 1; return k; };

test('parseStages and formatStages round-trip', () => {
  const rows = parseStages('list:1, tag:3,sequence_converted:7', key);
  expect(rows.map((r) => [r.type, r.id])).toEqual([['list', 1], ['tag', 3], ['sequence_converted', 7]]);
  expect(formatStages(rows)).toBe('list:1,tag:3,sequence_converted:7');
});

test('parseStages pads to two stages and drops junk', () => {
  expect(parseStages('', key).map((r) => [r.type, r.id])).toEqual([['list', 0], ['tag', 0]]);
  expect(parseStages('list:x,tag:2', key).map((r) => [r.type, r.id])).toEqual([['tag', 2], ['tag', 0]]);
  expect(parseStages('tag:1,tag:2,tag:3,tag:4,tag:5,tag:6,tag:7', key)).toHaveLength(6);
});

test('duration', () => {
  expect(duration(0)).toBe('0s');
  expect(duration(59)).toBe('59s');
  expect(duration(3600 * 3 + 120)).toBe('3h 2m');
  expect(duration(86400 * 2 + 3600 * 4)).toBe('2d 4h');
  expect(duration(86400)).toBe('1d');
});
