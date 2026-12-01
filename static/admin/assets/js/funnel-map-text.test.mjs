import { test, expect } from 'bun:test';
import { esc, mapText, nodeIDOf } from './funnel-map-text.js';

test('esc neutralises quotes, markup and newlines', () => {
  expect(esc('a "b" <script>#1\nx')).toBe('a #quot;b#quot; #lt;script#gt;#35;1 x');
});

test('mapText: nodes, edges, loops; unsafe IDs and dangling edges dropped', () => {
  const m = {
    nodes: [
      { id: 'l1', kind: 'list', name: 'L"1' },
      { id: 'r2', kind: 'rule', name: 'Loop', loop: true },
      { id: 't3', kind: 'tag', name: 'Hot', loop: true },
      { id: 'x"]; click', kind: 'rule', name: 'bad' },
    ],
    edges: [
      { from: 'l1', to: 'r2', label: 'subscribed' },
      { from: 'r2', to: 't3', label: 'add_tag', loop: true },
      { from: 't3', to: 'r2', label: 'tag_added', loop: true },
      { from: 'r2', to: 'zz9', label: 'x' },
    ],
  };
  const out = mapText(m, { label: (n) => [n.name, '1 <b>'], edgeLabel: (e) => e.label });
  expect(out).toContain('l1[/"L#quot;1<br/>1 #lt;b#gt;"/]');
  expect(out).toContain('r2(["Loop<br/>1 #lt;b#gt;"])');
  expect(out).toContain('t3{{"Hot<br/>1 #lt;b#gt;"}}');
  expect(out).toContain('l1 -->|"subscribed"| r2');
  expect(out).toContain('class r2,t3 loop');
  expect(out).toContain('linkStyle 1,2 stroke');
  expect(out).not.toContain('click');
  expect(out).not.toContain('zz9');
});

test('esc neutralises Mermaid directives', () => {
  expect(esc('%%{init: {"themeCSS": "x"}}%%')).toBe('#37;#37;{init: {#quot;themeCSS#quot;: #quot;x#quot;}}#37;#37;');
  expect(esc('open %%{a')).not.toContain('%');
  expect(esc('a\u2028b')).toBe('a b');
});

test('nodeIDOf: data-id, plain and prefixed DOM ids', () => {
  expect(nodeIDOf('s7', '')).toBe('s7');
  expect(nodeIDOf(undefined, 'flowchart-s7-0')).toBe('s7');
  expect(nodeIDOf(undefined, 'funnel-map-svg-flowchart-r12-3')).toBe('r12');
  expect(nodeIDOf('', 'something-else')).toBe('');
});
