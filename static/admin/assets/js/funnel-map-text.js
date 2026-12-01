// Builds the Mermaid flowchart of a funnel map (internal/reports Map).
// Every name and label is user text: it's escaped with Mermaid's entity
// codes, so it can't break out of its quotes or add markup (Mermaid also
// runs in strict security mode).

// esc escapes text for a quoted Mermaid label.
export function esc(s) {
  return String(s ?? '')
    .replace(/#/g, '#35;')
    // %% starts Mermaid directives and comments anywhere in the text.
    .replace(/%/g, '#37;')
    .replace(/"/g, '#quot;')
    .replace(/</g, '#lt;')
    .replace(/>/g, '#gt;')
    .replace(/[\r\n\u2028\u2029]+/g, ' ');
}

// Node shapes by kind: [open, close].
const SHAPES = {
  list: ['[/', '/]'],
  tag: ['{{', '}}'],
  campaign: ['>', ']'],
  rule: ['([', '])'],
  sequence: ['[', ']'],
};

// SAFE_ID is what node IDs from the server look like ("s7", "t10").
const SAFE_ID = /^[a-z][0-9]+$/;

// mapText returns the flowchart for map m. label(kind, node) is a node's
// text lines; edgeLabel(edge) an edge's text.
export function mapText(m, { label, edgeLabel }) {
  const lines = ['flowchart LR'];
  const ids = new Set();
  for (const n of m.nodes || []) {
    if (!SAFE_ID.test(n.id) || !SHAPES[n.kind]) {
      continue;
    }
    ids.add(n.id);
    const [o, c] = SHAPES[n.kind];
    const text = label(n).map(esc).join('<br/>');
    lines.push(`  ${n.id}${o}"${text}"${c}`);
  }
  const loopEdges = [];
  let i = 0;
  for (const e of m.edges || []) {
    if (!ids.has(e.from) || !ids.has(e.to)) {
      continue;
    }
    lines.push(`  ${e.from} -->|"${esc(edgeLabel(e))}"| ${e.to}`);
    if (e.loop) {
      loopEdges.push(i);
    }
    i += 1;
  }
  for (const kind of Object.keys(SHAPES)) {
    const of = (m.nodes || []).filter((n) => n.kind === kind && ids.has(n.id)).map((n) => n.id);
    if (of.length) {
      lines.push(`  class ${of.join(',')} k_${kind}`);
    }
  }
  const loops = (m.nodes || []).filter((n) => n.loop && ids.has(n.id)).map((n) => n.id);
  if (loops.length) {
    lines.push(`  class ${loops.join(',')} loop`);
  }
  if (loopEdges.length) {
    lines.push(`  linkStyle ${loopEdges.join(',')} stroke:#d6336c,stroke-width:3px`);
  }
  // Colours come from the Mermaid theme (light or dark); only loops stand out.
  lines.push('  classDef loop stroke:#d6336c,stroke-width:3px');
  return lines.join('\n');
}

// nodeIDOf returns the map node ID of a rendered Mermaid node group: its
// data-id, or from its DOM id ("flowchart-s7-0", which Mermaid 12 prefixes
// with the diagram's id: "funnel-map-svg-flowchart-s7-0"). "" if none.
export function nodeIDOf(dataID, domID) {
  if (dataID && SAFE_ID.test(dataID)) {
    return dataID;
  }
  const m = String(domID || '').match(/(?:^|-)flowchart-([a-z][0-9]+)-\d+$/);
  return m ? m[1] : '';
}
