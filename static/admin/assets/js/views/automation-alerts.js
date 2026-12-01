import Alpine from 'alpinejs';
import { api } from '../main.js';

// automationAlerts dismisses automation alerts in the admin banner.
function automationAlerts() {
  return {
    async dismiss(id, el) {
      await api('alerts', `/automation/alerts/${id}`, 'DELETE');
      el.closest('[role="alert"]').remove();
      if (!this.$el.querySelector('[role="alert"]')) {
        this.$el.remove();
      }
    },
  };
}

document.addEventListener('alpine:init', () => {
  Alpine.data('automationAlerts', automationAlerts);
}, { once: true });
