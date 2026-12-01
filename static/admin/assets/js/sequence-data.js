import { api } from './main.js';
import { nextKey } from './conditions-json.js';

// Data for the sequence pages.

// listsAndTags loads the lists and tags the user may use in the brand.
export async function listsAndTags(group) {
  const [lists, tags] = await Promise.all([
    api(group, '/lists?minimal=true&per_page=all'),
    api(group, '/tags'),
  ]);
  return { lists: (lists && lists.results) || lists || [], tags: tags || [] };
}

// isDoubleOptin reports whether list id (in lists) is double opt-in.
export function isDoubleOptin(lists, id) {
  const l = lists.find((x) => x.id === Number(id));
  return !!l && l.optin === 'double';
}

const ACTION_FIELD = {
  add_tag: 'tag_id',
  remove_tag: 'tag_id',
  enroll_in_sequence: 'sequence_id',
  stop_sequence: 'sequence_id',
  add_to_list: 'list_id',
  remove_from_list: 'list_id',
};

// actionField is the ID field of an action type.
export const actionField = (type) => ACTION_FIELD[type];

// actionsFromJSON turns step actions into editor rows.
export function actionsFromJSON(list) {
  return (list || []).map((a) => ({
    key: nextKey(),
    type: a.type,
    target: a[ACTION_FIELD[a.type]] || 0,
  }));
}

// actionsToJSON turns editor rows into step actions, leaving out
// incomplete ones; null for none.
export function actionsToJSON(rows) {
  const out = rows
    .filter((r) => ACTION_FIELD[r.type] && Number(r.target) > 0)
    .map((r) => ({ type: r.type, [ACTION_FIELD[r.type]]: Number(r.target) }));
  return out.length ? out : null;
}
