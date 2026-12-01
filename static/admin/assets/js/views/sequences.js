import Alpine from 'alpinejs';
import { api, i18n } from '../main.js';
import * as u from '../utils.js';
import { listsAndTags, isDoubleOptin } from '../sequence-data.js';

// The Sequences index: a new sequence is created as a draft with its name,
// list and trigger, then built on its own page.

const blank = () => ({
  name: '', list_id: '', trigger: 'on_subscribe', trigger_tag_id: 0,
});

function sequencesView() {
  return {
    form: blank(),
    lists: [],
    tags: [],

    async onNew() {
      this.form = blank();
      this.$refs.newDialog.showModal();
      Object.assign(this, await listsAndTags('sequences'));
    },

    isDoubleOptin(id) {
      return isDoubleOptin(this.lists, id);
    },

    async onCreate() {
      const f = this.form;
      const d = await api('sequences', '/sequences', 'POST', {
        name: f.name,
        list_id: Number(f.list_id),
        trigger: f.trigger,
        trigger_tag_id: f.trigger === 'tag_added' ? Number(f.trigger_tag_id) : 0,
      });
      u.redirect(`/admin/automations/sequences/${d.id}`, {
        message: i18n.ts('globals.messages.created', { name: d.name }),
      });
    },
  };
}

document.addEventListener('alpine:init', () => {
  Alpine.data('sequencesView', sequencesView);
}, { once: true });
