// Run: node --test static/admin/assets/js/conditions-json.test.mjs
import { test } from 'node:test';
import assert from 'node:assert/strict';
import { treeFromJSON, treeToJSON, newLeaf } from './conditions-json.js';

const roundTrip = (j) => treeToJSON(treeFromJSON(j));

test('round-trips what the builder can show', () => {
  for (const j of [
    { type: 'has_tag', tag_id: 3 },
    { type: 'on_list', list_id: 1 },
    { type: 'attribute', key: 'plan.tier', op: 'eq', value: 'gold' },
    { type: 'attribute', key: 'age', op: 'eq', value: 30 },
    { type: 'attribute', key: 'age', op: 'gte', value: 18 },
    { type: 'attribute', key: 'vip', op: 'exists' },
    { type: 'clicked', campaign_id: 5, url: 'https://x.test', within_days: 7 },
    { type: 'not_opened' },
    { type: 'subscribed_for', op: 'less', days: 7, list_id: 2 },
    { type: 'in_sequence', sequence_id: 4 },
    { any: [{ type: 'completed_sequence', sequence_id: 4 }, { type: 'converted_in_sequence', sequence_id: 5 }] },
    { any: [{ type: 'has_tag', tag_id: 1 }, { type: 'clicked' }] },
    { not: { any: [{ type: 'has_tag', tag_id: 1 }] } },
    { all: [{ type: 'has_tag', tag_id: 1 }, { any: [{ type: 'opened' }, { type: 'clicked' }] }] },
    { all: [{ type: 'clicked' }, { not: { any: [{ type: 'lacks_tag', tag_id: 2 }, { type: 'opened' }] } }] },
  ]) {
    assert.deepEqual(roundTrip(j), j, JSON.stringify(j));
  }
});

test('deeper or unknown trees go to the JSON editor', () => {
  assert.equal(treeFromJSON({ all: [{ any: [{ all: [{ type: 'clicked' }] }] }] }), null);
  assert.equal(treeFromJSON({ not: { type: 'clicked' } }), null);
  assert.equal(treeFromJSON({ all: [{ foo: 1 }] }), null);
});

test('incomplete conditions are left out', () => {
  const root = { op: 'all', items: [newLeaf('has_tag'), { ...newLeaf('attribute'), attr: '' }] };
  assert.equal(treeToJSON(root), null);

  const tag = { ...newLeaf('has_tag'), tag_id: 4 };
  root.items.push(tag);
  assert.deepEqual(treeToJSON(root), { type: 'has_tag', tag_id: 4 });

  root.op = 'any';
  assert.deepEqual(treeToJSON(root), { any: [{ type: 'has_tag', tag_id: 4 }] });
});

test('conditions the editor can\'t show exactly open as JSON', () => {
  for (const j of [
    { type: 'in_sequence', sequence_id: 1, tag_id: 2 },
    { type: 'clicked', link_id: 3 },
    { type: 'attribute', key: 'a', op: 'like', value: 'x' },
    { type: 'subscribed_for', op: 'around', days: 3 },
    { type: 'attribute', key: 'id', op: 'eq', value: 123456789012345678 },
    { any: [{ type: 'has_tag', tag_id: 1 }, { type: 'clicked', link_id: 2 }] },
  ]) {
    assert.equal(treeFromJSON(j), null, JSON.stringify(j));
  }
});

test('values take the right type', () => {
  const l = { ...newLeaf('attribute'), attr: 'age', op: 'eq', value: '30' };
  assert.deepEqual(treeToJSON({ op: 'all', items: [l] }), { type: 'attribute', key: 'age', op: 'eq', value: '30' });
  l.numeric = true;
  assert.deepEqual(treeToJSON({ op: 'all', items: [l] }), { type: 'attribute', key: 'age', op: 'eq', value: 30 });
  l.op = 'lt';
  l.numeric = false;
  assert.deepEqual(treeToJSON({ op: 'all', items: [l] }), { type: 'attribute', key: 'age', op: 'lt', value: 30 });
  // An empty or non-numeric number is incomplete.
  l.value = '';
  assert.equal(treeToJSON({ op: 'all', items: [l] }), null);
  l.value = 'abc';
  assert.equal(treeToJSON({ op: 'all', items: [l] }), null);
  // A url only goes with clicks.
  const o = { ...newLeaf('opened'), url: 'https://x' };
  assert.deepEqual(treeToJSON({ op: 'all', items: [o] }), { type: 'opened' });
});

test('a sequence condition without a sequence is incomplete', () => {
  assert.equal(treeToJSON({ op: 'all', items: [newLeaf('in_sequence')] }), null);
});
