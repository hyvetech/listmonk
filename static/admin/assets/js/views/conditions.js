import Alpine from 'alpinejs';
import { api, i18n } from '../main.js';
import * as u from '../utils.js';

// The condition builder (static/admin/partials/conditions.html). It edits
// a root group of conditions and sub-groups (two levels), converting to and
// from the condition JSON of internal/conditions. Deeper trees are edited
// as JSON.

import {
  newLeaf, nextKey, treeFromJSON, treeToJSON, defaultOp, TRACKING, SEQUENCE_TYPES,
} from '../conditions-json.js';

// conditionBuilder is the builder state, used as `cb` by the partial.
// With sequences (users with automations:get), it offers the sequence
// conditions; without, conditions using them open as JSON.
export function conditionBuilder({ individualTracking = true, sequences = false } = {}) {
  return {
    root: { op: 'all', items: [] },
    raw: false,
    rawText: '',
    individualTracking,
    withSequences: sequences,
    tags: [],
    lists: [],
    campaigns: [],
    sequences: [],
    loaded: false,

    async load() {
      if (this.loaded) {
        return;
      }
      // Campaigns include sequence step e-mails (type=all): clicks and
      // opens of a step are conditions too.
      const [tags, lists, camps, seqs] = await Promise.all([
        api('conditions', '/tags'),
        api('conditions', '/lists?minimal=true&per_page=all'),
        api('conditions', '/campaigns?no_body=true&per_page=all&type=all'),
        this.withSequences ? api('conditions', '/sequences') : Promise.resolve([]),
      ]);
      this.tags = tags || [];
      this.lists = (lists && lists.results) || lists || [];
      this.campaigns = (camps && camps.results) || [];
      this.sequences = seqs || [];
      this.loaded = true;
    },

    set(json) {
      this.raw = false;
      this.root = { op: 'all', items: [] };
      if (!json) {
        return;
      }
      if (!this.parse(json)) {
        this.raw = true;
        this.rawText = JSON.stringify(json, null, 2);
      }
    },

    // parse loads a condition into the editor; false if it can't show it.
    parse(json) {
      const root = treeFromJSON(json);
      if (!root) {
        return false;
      }
      const leaves = root.items.flatMap((it) => (it.items ? it.items : [it]));
      if (!this.withSequences && leaves.some((l) => SEQUENCE_TYPES.includes(l.type))) {
        return false;
      }
      this.root = root;
      return true;
    },

    // value returns the condition JSON, or null when there's nothing to
    // filter by. Incomplete conditions are left out.
    value() {
      if (this.raw) {
        try {
          return JSON.parse(this.rawText);
        } catch {
          u.toast(i18n.t('conditions.errInvalidJSON'), 'danger');
          return undefined;
        }
      }
      return treeToJSON(this.root);
    },

    addLeaf(list) {
      list.push(newLeaf());
    },

    addGroup() {
      this.root.items.push({ key: nextKey(), op: 'any', items: [newLeaf()] });
    },

    remove(list, i) {
      list.splice(i, 1);
    },

    // resetLeaf fits a leaf to its new type, keeping what still applies
    // (has_tag <-> lacks_tag keeps the tag, and so on).
    resetLeaf(l) {
      l.op = defaultOp(l.type, l.op);
    },

    toRaw() {
      this.rawText = JSON.stringify(this.value() || { all: [] }, null, 2);
      this.raw = true;
    },

    canEdit() {
      try {
        const j = JSON.parse(this.rawText);
        return !!j;
      } catch {
        return false;
      }
    },

    fromRaw() {
      try {
        const j = JSON.parse(this.rawText);
        if (this.parse(j)) {
          this.raw = false;
        } else {
          u.toast(i18n.t('conditions.jsonOnly'), 'warning');
        }
      } catch {
        u.toast(i18n.t('conditions.errInvalidJSON'), 'danger');
      }
    },

    usesTracking() {
      const leaves = this.root.items.flatMap((it) => (it.items ? it.items : [it]));
      return this.raw ? /"(not_)?(clicked|opened)"/.test(this.rawText) : leaves.some((l) => TRACKING.includes(l.type));
    },
  };
}

// subscriberCondFilter is "Filter by condition" on the subscribers page:
// the condition goes in the URL (cond) and the server filters by it.
function subscriberCondFilter({ individualTracking = true, sequences = false } = {}) {
  const params = new URLSearchParams(window.location.search);
  let current = null;
  try {
    current = params.get('cond') ? JSON.parse(params.get('cond')) : null;
  } catch {
    current = null;
  }

  return {
    cb: conditionBuilder({ individualTracking, sequences }),
    active: !!current,
    preview: null,

    get clearURL() {
      const q = new URLSearchParams(window.location.search);
      q.delete('cond');
      q.delete('page');
      const qs = q.toString();
      return `${window.location.pathname}${qs ? `?${qs}` : ''}`;
    },

    get previewText() {
      return this.preview ? i18n.ts('conditions.previewCount', { num: this.preview.total }) : '';
    },

    async open() {
      this.preview = null;
      this.cb.set(current);
      this.$refs.condDialog.showModal();
      await this.cb.load();
    },

    async onPreview() {
      const condition = this.cb.value();
      if (condition === undefined) {
        return;
      }
      this.preview = await api('conditions', '/conditions/preview', 'POST', { condition: condition || { all: [] } });
    },

    async apply() {
      const condition = this.cb.value();
      if (condition === undefined) {
        return;
      }
      if (condition) {
        // Validate first, so a bad condition shows its error here.
        await api('conditions', '/conditions/preview', 'POST', { condition });
      }
      const q = new URLSearchParams(window.location.search);
      q.delete('page');
      if (condition) {
        q.set('cond', JSON.stringify(condition));
      } else {
        q.delete('cond');
      }
      window.location.href = `${window.location.pathname}?${q.toString()}`;
    },
  };
}

document.addEventListener('alpine:init', () => {
  Alpine.data('subscriberCondFilter', subscriberCondFilter);
}, { once: true });
