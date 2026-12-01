// Conversion between the condition builder's editor state and the
// condition JSON of internal/conditions. No imports: unit tested with
// node --test (conditions-json.test.mjs).

let seq = 0;
export const nextKey = () => {
  seq += 1;
  return seq;
};

// The types and fields the editor shows.
export const EDITOR_FIELDS = {
  has_tag: ['type', 'tag_id'],
  lacks_tag: ['type', 'tag_id'],
  on_list: ['type', 'list_id'],
  not_on_list: ['type', 'list_id'],
  attribute: ['type', 'key', 'op', 'value'],
  clicked: ['type', 'campaign_id', 'url', 'within_days'],
  not_clicked: ['type', 'campaign_id', 'url', 'within_days'],
  opened: ['type', 'campaign_id', 'within_days'],
  not_opened: ['type', 'campaign_id', 'within_days'],
  subscribed_for: ['type', 'op', 'days', 'list_id'],
  in_sequence: ['type', 'sequence_id'],
  completed_sequence: ['type', 'sequence_id'],
  converted_in_sequence: ['type', 'sequence_id'],
};
export const SEQUENCE_TYPES = ['in_sequence', 'completed_sequence', 'converted_in_sequence'];
export const EDITOR_TYPES = Object.keys(EDITOR_FIELDS);
export const ATTR_OPS = ['eq', 'neq', 'contains', 'not_contains', 'starts_with', 'gt', 'gte', 'lt', 'lte', 'exists', 'not_exists'];
const NUM_OPS = ['gt', 'gte', 'lt', 'lte'];

// defaultOp is the operator a leaf of the type starts with, or keeps if
// it fits.
export function defaultOp(type, op) {
  if (type === 'subscribed_for') {
    return op === 'more' || op === 'less' ? op : 'more';
  }
  return ATTR_OPS.includes(op) ? op : 'eq';
}

export const TRACKING = ['clicked', 'not_clicked', 'opened', 'not_opened'];

export function newLeaf(type = 'has_tag') {
  return {
    key: nextKey(),
    type,
    tag_id: 0,
    list_id: 0,
    campaign_id: 0,
    sequence_id: 0,
    url: '',
    within_days: 0,
    attr: '',
    op: type === 'subscribed_for' ? 'more' : 'eq',
    value: '',
    numeric: false,
    days: 30,
  };
}

// leafToJSON returns the condition JSON of a leaf, or null if incomplete.
export function leafToJSON(l) {
  const n = (v) => Number(v) || 0;
  switch (l.type) {
    case 'has_tag':
    case 'lacks_tag':
      return n(l.tag_id) ? { type: l.type, tag_id: n(l.tag_id) } : null;
    case 'on_list':
    case 'not_on_list':
      return n(l.list_id) ? { type: l.type, list_id: n(l.list_id) } : null;
    case 'attribute': {
      if (!l.attr) {
        return null;
      }
      const out = { type: 'attribute', key: l.attr, op: l.op };
      if (l.op === 'exists' || l.op === 'not_exists') {
        return out;
      }
      const numeric = NUM_OPS.includes(l.op) || ((l.op === 'eq' || l.op === 'neq') && l.numeric);
      if (numeric) {
        // An empty or non-numeric value is incomplete, not 0.
        const v = String(l.value).trim();
        if (v === '' || !Number.isFinite(Number(v))) {
          return null;
        }
        out.value = Number(v);
      } else {
        out.value = String(l.value);
      }
      return out;
    }
    case 'clicked':
    case 'not_clicked':
    case 'opened':
    case 'not_opened': {
      const out = { type: l.type };
      if (n(l.campaign_id)) {
        out.campaign_id = n(l.campaign_id);
      }
      if (l.url && (l.type === 'clicked' || l.type === 'not_clicked')) {
        out.url = l.url;
      }
      if (n(l.within_days)) {
        out.within_days = n(l.within_days);
      }
      return out;
    }
    case 'in_sequence':
    case 'completed_sequence':
    case 'converted_in_sequence':
      return n(l.sequence_id) ? { type: l.type, sequence_id: n(l.sequence_id) } : null;
    case 'subscribed_for': {
      const out = { type: 'subscribed_for', op: l.op === 'less' ? 'less' : 'more', days: n(l.days) };
      if (n(l.list_id)) {
        out.list_id = n(l.list_id);
      }
      return out;
    }
    default:
      return null;
  }
}

// leafFromJSON returns the editor state of a leaf, or null if the builder
// can't show it.
export function leafFromJSON(j) {
  // Anything the editor can't show exactly (a type it doesn't offer, a
  // field it doesn't edit) returns null, so the condition opens as JSON
  // instead of being silently changed.
  if (!j || typeof j !== 'object' || !EDITOR_TYPES.includes(j.type)) {
    return null;
  }
  if (Object.keys(j).some((k) => !(EDITOR_FIELDS[j.type] || []).includes(k))) {
    return null;
  }
  if (j.type === 'attribute' && !ATTR_OPS.includes(j.op)) {
    return null;
  }
  // Numbers JS can't hold exactly stay in the JSON editor.
  if (typeof j.value === 'number' && !Number.isSafeInteger(Math.trunc(j.value))) {
    return null;
  }
  if (j.type === 'subscribed_for' && j.op !== 'more' && j.op !== 'less') {
    return null;
  }
  const l = newLeaf(j.type);
  Object.assign(l, {
    tag_id: j.tag_id || 0,
    list_id: j.list_id || 0,
    campaign_id: j.campaign_id || 0,
    sequence_id: j.sequence_id || 0,
    url: j.url || '',
    within_days: j.within_days || 0,
    days: j.days || 30,
  });
  if (j.op) {
    l.op = j.op;
  }
  if (j.type === 'attribute') {
    l.attr = j.key || '';
    l.numeric = typeof j.value === 'number';
    l.value = j.value === undefined ? '' : String(j.value);
  }
  return l;
}

export const groupJSON = (op, items) => {
  if (op === 'none') {
    return { not: { any: items } };
  }
  return op === 'any' ? { any: items } : { all: items };
};

// groupFromJSON returns {op, list} of a group node, or null.
export function groupFromJSON(j) {
  if (j && Array.isArray(j.all)) {
    return { op: 'all', list: j.all };
  }
  if (j && Array.isArray(j.any)) {
    return { op: 'any', list: j.any };
  }
  if (j && j.not && Array.isArray(j.not.any)) {
    return { op: 'none', list: j.not.any };
  }
  return null;
}

// treeFromJSON returns the editor tree ({op, items}) of a condition, or
// null if the builder can't show it (deeper than two levels, or unknown).
export function treeFromJSON(json) {
  const g = groupFromJSON(json);
  const top = g || { op: 'all', list: [json] };
  const items = [];
  for (const c of top.list) {
    const sub = groupFromJSON(c);
    if (sub) {
      const leaves = sub.list.map(leafFromJSON);
      if (leaves.some((l) => !l)) {
        return null;
      }
      items.push({ key: nextKey(), op: sub.op, items: leaves });
      continue;
    }
    const l = leafFromJSON(c);
    if (!l) {
      return null;
    }
    items.push(l);
  }
  return { op: top.op, items };
}

// treeToJSON returns the condition JSON of an editor tree, or null when
// there's nothing to filter by. Incomplete conditions are left out.
export function treeToJSON(root) {
  const items = [];
  for (const it of root.items) {
    if (it.items) {
      const leaves = it.items.map(leafToJSON).filter(Boolean);
      if (leaves.length) {
        items.push(groupJSON(it.op, leaves));
      }
      continue;
    }
    const j = leafToJSON(it);
    if (j) {
      items.push(j);
    }
  }
  if (!items.length) {
    return null;
  }
  if (items.length === 1 && root.op === 'all') {
    return items[0];
  }
  return groupJSON(root.op, items);
}
