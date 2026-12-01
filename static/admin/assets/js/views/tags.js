import Alpine from 'alpinejs';
import { api, i18n } from '../main.js';
import * as u from '../utils.js';

// tagsView is the Tags page: create, edit, merge and delete the brand's
// tags.
function tagsView() {
  const all = window._tags || [];
  const byID = (id) => all.find((t) => t.id === id);
  const blank = () => ({
    id: null, name: '', color: '#1f6feb', description: '', public_assignable: false,
  });

  return {
    form: blank(),
    merge: { from: null, into: 0 },

    onNew() {
      this.form = blank();
      this.$refs.tagDialog.showModal();
    },

    onEdit(id) {
      const t = byID(id);
      if (!t) {
        return;
      }
      this.form = {
        id: t.id,
        name: t.name,
        color: t.color || '#1f6feb',
        description: t.description,
        public_assignable: t.public_assignable,
      };
      this.$refs.tagDialog.showModal();
    },

    async onSubmit() {
      const { id, ...payload } = this.form;
      const data = id
        ? await api('tags', `/tags/${id}`, 'PUT', payload)
        : await api('tags', '/tags', 'POST', payload);
      const key = id ? 'globals.messages.updated' : 'globals.messages.created';
      u.reload({ message: i18n.ts(key, { name: data.name }) });
    },

    async onDelete(id) {
      const t = byID(id);
      if (!t) {
        return;
      }
      const msg = i18n.ts('tags.confirmDelete', { name: t.name, num: t.subscriber_count });
      if (!(await u.confirm(msg))) {
        return;
      }
      await api('tags', `/tags/${id}`, 'DELETE');
      u.reload({ message: i18n.ts('globals.messages.deleted', { name: t.name }) });
    },

    onOpenMerge(id) {
      this.merge = { from: byID(id) || null, into: 0 };
      if (this.merge.from) {
        this.$refs.mergeDialog.showModal();
        // Options render after the reset; show the placeholder again.
        this.$nextTick(() => { this.$refs.mergeDialog.querySelector('select').value = '0'; });
      }
    },

    // Tags of the same brand the merged tag can go into.
    get mergeTargets() {
      const from = this.merge.from;
      return from ? all.filter((t) => t.brand_id === from.brand_id && t.id !== from.id) : [];
    },

    get mergeHelp() {
      return this.merge.from ? i18n.ts('tags.mergeHelp', { name: this.merge.from.name }) : '';
    },

    async onMerge() {
      if (!this.merge.from || !this.merge.into) {
        return;
      }
      await api('tags', `/tags/${this.merge.from.id}/merge`, 'POST', { into_id: this.merge.into });
      u.reload({ message: i18n.t('tags.merged') });
    },
  };
}

// tagLabel is a tag's name, with its brand when the tags shown span
// brands ("All brands").
export function tagLabel(t, shown) {
  const brands = new Set((shown || []).map((x) => x.brand_id));
  return brands.size > 1 && t.brand_name ? `${t.name} (${t.brand_name})` : t.name;
}

// subscriberTags is the tag chips and picker on the subscriber page.
function subscriberTags({ subID, canManage = false } = {}) {
  return {
    canManage,
    tags: [],
    all: [],
    loaded: false,

    tagLabel,

    async init() {
      try {
        const [held, all] = await Promise.all([
          api('tags', `/subscribers/${subID}/tags`),
          canManage ? api('tags', '/tags') : Promise.resolve([]),
        ]);
        this.tags = held || [];
        this.all = all || [];
      } finally {
        this.loaded = true;
      }
    },

    get addable() {
      const have = new Set(this.tags.map((t) => t.id));
      return this.all.filter((t) => !have.has(t.id));
    },

    async change(action, ids) {
      const out = await api('tags', '/subscribers/tags', 'PUT', { ids: [subID], action, target_tag_ids: ids });
      if (out && out.skipped) {
        // "All brands": the subscriber isn't in that tag's brand.
        u.toast(i18n.ts('tags.bulkDoneSkipped', { num: out.changed, skipped: out.skipped }), 'warning');
      }
      this.tags = (await api('tags', `/subscribers/${subID}/tags`)) || [];
    },

    async onAdd(event) {
      const id = Number(event.target.value);
      event.target.value = '';
      if (id) {
        await this.change('add', [id]);
      }
    },

    async onRemove(t) {
      await this.change('remove', [t.id]);
    },
  };
}

// tagFilterIDs returns the tag filter (tag_id) of the current URL.
function tagFilterIDs() {
  return new URLSearchParams(window.location.search).getAll('tag_id').map(Number).filter((n) => n > 0);
}

// subscriberTagFilter is the tag filter on the subscribers page.
function subscriberTagFilter() {
  const ids = tagFilterIDs();

  return {
    all: [],
    tagLabel,

    async init() {
      this.all = (await api('tags', '/tags')) || [];
    },

    get active() {
      return this.all.filter((t) => ids.includes(t.id));
    },

    get choices() {
      return this.all.filter((t) => !ids.includes(t.id));
    },

    // The current URL with the tag filter changed, from the first page.
    url(add, drop) {
      const q = new URLSearchParams(window.location.search);
      q.delete('page');
      q.delete('tag_id');
      ids.filter((id) => id !== drop).forEach((id) => q.append('tag_id', id));
      if (add) {
        q.append('tag_id', add);
      }
      const qs = q.toString();
      return `${window.location.pathname}${qs ? `?${qs}` : ''}`;
    },

    urlWithout(id) {
      return this.url(null, id);
    },

    onPick(event) {
      const id = Number(event.target.value);
      if (id) {
        window.location.href = this.url(id, null);
      }
    },
  };
}

document.addEventListener('alpine:init', () => {
  Alpine.data('tagsView', tagsView);
  Alpine.data('subscriberTags', subscriberTags);
  Alpine.data('subscriberTagFilter', subscriberTagFilter);
}, { once: true });
