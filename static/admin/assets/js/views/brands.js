import Alpine from 'alpinejs';
import { api, urls, i18n } from '../main.js';
import * as u from '../utils.js';

// brandsView is the Settings → Brands index component.
function brandsView() {
  return {
    async onDelete(id, name) {
      if (!(await u.confirm(i18n.t('globals.messages.confirm')))) {
        return;
      }
      await api('brands', `/brands/${id}`, 'DELETE');
      u.reload({ message: i18n.ts('globals.messages.deleted', { name }) });
    },
  };
}

// brandForm is the brand create/edit component.
function brandForm({ isNew = true, canManage = false } = {}) {
  const b = window._brand || {};

  return {
    canManage,
    _mediaTarget: null,
    form: {
      id: b.id || null,
      name: b.name || '',
      slug: b.slug || '',
      root_url: b.root_url || '',
      site_url: b.site_url || '',
      logo_url: b.logo_url || '',
      favicon_url: b.favicon_url || '',
      from_addresses: [...(b.from_addresses || [])],
      default_template_id: b.default_template_id || 0,
      footer: b.footer || '',
    },

    init() {
      // The media picker (an iframe) posts the picked file.
      window.addEventListener('message', (e) => {
        if (e.origin !== window.location.origin || e.source !== this.$refs.mediaFrame?.contentWindow) {
          return;
        }
        if (e.data?.type === 'media-select' && this._mediaTarget) {
          this.form[this._mediaTarget] = e.data.media.url;
          this.$refs.mediaDialog.close();
        }
      });
    },

    // onOpenMedia picks (or uploads) the logo or favicon in the media
    // library. Its URL is shown on the brand's own host in pages and e-mails.
    onOpenMedia(field) {
      this._mediaTarget = field;
      this.$refs.mediaFrame.src = `${urls.admin}/campaigns/media/fragment?t=${Date.now()}`;
      this.$refs.mediaDialog.showModal();
    },

    onMediaClose() {
      this._mediaTarget = null;
    },

    async onSubmit() {
      if (!this.canManage) {
        return;
      }

      const payload = {
        ...this.form,
        default_template_id: this.form.default_template_id || null,
      };
      delete payload.id;

      if (isNew) {
        const data = await api('brands.save', '/brands', 'POST', payload);
        u.redirect(`${urls.admin}/settings/brands/${data.id}`, { message: i18n.ts('globals.messages.created', { name: data.name }) });
        return;
      }

      const data = await api('brands.save', `/brands/${this.form.id}`, 'PUT', payload);
      u.reload({ message: i18n.ts('globals.messages.updated', { name: data.name }) });
    },
  };
}

document.addEventListener('alpine:init', () => {
  Alpine.data('brandsView', brandsView);
  Alpine.data('brandForm', brandForm);
}, { once: true });
