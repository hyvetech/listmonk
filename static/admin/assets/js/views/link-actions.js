import Alpine from 'alpinejs';
import { api, i18n } from '../main.js';
import * as u from '../utils.js';

// The campaign editor's Link actions tab: the e-mail's tracked links (as
// saved) and their link rules. Adding one makes a rule: clicking the link
// adds a tag or enrolls in a sequence, once per subscriber.

function linkActions({ campaignID, canManage = false }) {
  return {
    campaignID,
    canManage,
    urls: [],
    rules: [],
    tags: [],
    sequences: [],
    form: {},
    loaded: false,

    ts: (k, p) => i18n.ts(k, p),

    async init() {
      await this.load();
    },

    async load() {
      const [d, tags, seqs] = await Promise.all([
        api('linkActions', `/campaigns/${this.campaignID}/link-actions`),
        this.tags.length ? Promise.resolve(this.tags) : api('linkActions', '/tags'),
        this.sequences.length ? Promise.resolve(this.sequences) : api('linkActions', '/sequences'),
      ]);
      this.tags = tags || [];
      this.sequences = (seqs || []).filter((s) => s.status !== 'archived');
      this.rules = d.rules || [];
      for (const url of d.urls || []) {
        if (!Object.hasOwn(this.form, url)) {
          this.form[url] = { type: 'add_tag', target: 0 };
        }
      }
      this.urls = d.urls || [];
      this.loaded = true;
    },

    rulesFor(url) {
      return this.rules.filter((r) => r.trigger_url === url);
    },

    targets(type) {
      return type === 'add_tag' ? this.tags : this.sequences;
    },

    ruleURL(r) {
      return `/admin/automations/rules/${r.id}`;
    },

    // describe is "Add tag: VIP" for a link rule.
    describe(r) {
      return (r.actions || []).map((a) => {
        const list = a.type === 'add_tag' ? this.tags : this.sequences;
        const id = a.tag_id || a.sequence_id;
        const o = list.find((x) => x.id === id);
        return `${i18n.t(`rules.link.${a.type}`)}: ${o ? o.name : `#${id}`}`;
      }).join(', ');
    },

    async onAdd(url) {
      const f = this.form[url];
      const field = f.type === 'add_tag' ? 'tag_id' : 'sequence_id';
      await api('linkActions', `/campaigns/${this.campaignID}/link-actions`, 'POST', {
        url, action: { type: f.type, [field]: Number(f.target) },
      });
      this.form[url] = { type: f.type, target: 0 };
      u.toast(i18n.t('rules.linkActionAdded'));
      await this.load();
    },
  };
}

document.addEventListener('alpine:init', () => {
  Alpine.data('linkActions', linkActions);
}, { once: true });
