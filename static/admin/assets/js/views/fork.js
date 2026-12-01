import Alpine from 'alpinejs';
import { api, i18n } from '../main.js';
import * as u from '../utils.js';

// fork: Alpine components for the fork's partials on upstream pages.

// userBrands restricts a user to brands (user edit page).
function userBrands({ userID }) {
  return {
    brandIDs: [],

    // Save stays disabled until the current restriction has loaded, so a
    // failed load can't save [] and lift the restriction.
    loaded: false,

    async init() {
      this.brandIDs = (await api('userBrands', `/users/${userID}/brands`)) || [];
      this.loaded = true;
    },

    async onSave() {
      if (!this.loaded) {
        return;
      }
      this.brandIDs = await api('userBrands', `/users/${userID}/brands`, 'PUT', { brand_ids: this.brandIDs });
      u.toast(i18n.ts('globals.messages.updated', { name: i18n.t('brands.userBrands') }));
    },
  };
}

// listMove moves a list to another brand (list edit page): check shows
// the dry-run plan, move applies it.
function listMove({ listID }) {
  return {
    brandID: 0,
    plan: null,

    reason(r) {
      return i18n.t(`brands.move.reason.${r}`);
    },

    async onCheck() {
      this.plan = await api('listMove', `/lists/${listID}/move?to_brand_id=${this.brandID}`);
    },

    async onMove() {
      if (!(await u.confirm(i18n.t('globals.messages.confirm')))) {
        return;
      }
      await api('listMove', `/lists/${listID}/move`, 'POST', { brand_id: this.brandID });
      u.reload({ message: i18n.t('brands.move.done') });
    },
  };
}

document.addEventListener('alpine:init', () => {
  Alpine.data('userBrands', userBrands);
  Alpine.data('listMove', listMove);
});
