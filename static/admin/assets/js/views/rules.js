import Alpine from 'alpinejs';
import { api, i18n } from '../main.js';
import * as u from '../utils.js';
import { confirmCycle } from '../rule-data.js';

// The Rules index: each rule's enabled switch. Enabling a rule that closes
// a cycle with other rules and sequences asks first.

function rulesView() {
  return {
    async onToggle(id, ev) {
      const el = ev.target;
      const enabled = el.checked;
      try {
        let confirmed = false;
        if (enabled) {
          const rule = await api('rules', `/rules/${id}`);
          confirmed = await confirmCycle('rules', { ...rule, enabled: true });
          if (confirmed === null) {
            el.checked = false;
            return;
          }
        }
        const out = await api('rules', `/rules/${id}/enabled`, 'PUT', { enabled, confirm_cycle: confirmed });
        u.toast(i18n.ts(out.enabled ? 'rules.enabledToast' : 'rules.disabledToast', { name: out.name }));
      } catch {
        el.checked = !enabled;
      }
    },
  };
}

document.addEventListener('alpine:init', () => {
  Alpine.data('rulesView', rulesView);
}, { once: true });
