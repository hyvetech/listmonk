import { api, i18n } from './main.js';
import * as u from './utils.js';

// Shared by the rule pages.

// cycleText is a cycle of rules and sequences as text ("Rule A → Sequence
// B → Rule A"); ones the user can't see have no name.
export function cycleText(path) {
  return path.map((a) => {
    const kind = i18n.t(a.kind === 'rule' ? 'rules.rule' : 'sequences.sequence');
    return a.name ? `${kind} “${a.name}”` : `${kind} (${i18n.t('rules.hidden')})`;
  }).join(' → ');
}

// confirmCycle checks whether a rule, enabled, would close a cycle and if
// so asks to confirm. It returns null to stop, or whether a cycle was
// confirmed.
export async function confirmCycle(group, rule) {
  const { cycle } = await api(group, '/rules/cycle', 'POST', rule);
  if (!cycle.length) {
    return false;
  }
  const ok = await u.confirm(`${i18n.t('rules.confirmCycle')}\n\n${cycleText(cycle)}`);
  return ok ? true : null;
}
