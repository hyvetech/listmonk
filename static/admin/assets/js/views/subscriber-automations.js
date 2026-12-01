import Alpine from 'alpinejs';
import { api, i18n } from '../main.js';
import * as u from '../utils.js';

// A subscriber's automations in the selected brand (subscriber view):
// sequences with each step sent, rule runs, the enrollment actions, and
// the subscriber's event history in the brand.

const eventsPerPage = 50;

function subscriberAutomations({ subID, canManage = false }) {
  return {
    subID,
    canManage,
    data: { enrollments: [], rule_runs: [] },
    sequences: [],
    loaded: false,
    enrollSeq: 0,
    moving: 0,
    moveStep: 0,
    moveSteps: [],
    events: [],
    eventsLoaded: false,
    moreEvents: false,

    t: (k) => i18n.t(k),
    niceDate: (d) => u.niceDate(d),

    async init() {
      // Each load on its own: api() has shown its error.
      try {
        await this.load();
      } catch { /* shown */ }
      try {
        await this.loadEvents();
      } catch { /* shown */ }
      if (this.canManage) {
        try {
          const seqs = await api('subAutomations', '/sequences');
          this.sequences = (seqs || []).filter((q) => q.status === 'active' || q.status === 'paused');
        } catch { /* shown */ }
      }
    },

    async load() {
      this.data = await api('subAutomations', `/subscribers/${this.subID}/automations`);
      this.loaded = true;
    },

    // loadEvents reads the next page of events (older than the last shown).
    async loadEvents() {
      const last = this.events.length ? this.events[this.events.length - 1].id : 0;
      const page = await api('subEvents', `/subscribers/${this.subID}/events?per_page=${eventsPerPage}&before=${last}`) || [];
      this.events = this.events.concat(page);
      this.moreEvents = page.length === eventsPerPage;
      this.eventsLoaded = true;
    },

    eventLabel: (ev) => i18n.t(`rules.event.${ev.type}`),

    // eventDetail names what an event is about: the list, tag, campaign,
    // link or sequence (and step). Objects since deleted show as such.
    eventDetail(ev) {
      const ref = ev.ref || {};
      const gone = i18n.t('events.deleted');
      switch (ev.type) {
        case 'subscribed':
        case 'confirmed':
        case 'unsubscribed':
          return ev.list_name || gone;
        case 'tag_added':
        case 'tag_removed':
          return ev.tag_name || gone;
        case 'link_clicked':
          return [ref.url || gone, ev.campaign_name].filter(Boolean).join(' · ');
        case 'email_opened':
          return ev.campaign_name || gone;
        case 'step_sent':
          return `${ev.sequence_name || gone} · ${i18n.ts('events.step', { num: ev.step_position || '?' })}`;
        case 'sequence_exited':
          return ref.reason ? `${ev.sequence_name || gone} (${i18n.t(`sequences.reason.${ref.reason}`)})` : (ev.sequence_name || gone);
        default:
          return ev.sequence_name || gone;
      }
    },

    // eventSource is how a tag was added or removed (manual, rule, ...).
    eventSource: (ev) => (ev.ref && ev.ref.source ? i18n.ts('events.via', { source: ev.ref.source }) : ''),

    statusText(e) {
      const s = i18n.t(`sequences.enrollment.${e.status}`);
      return e.stopped_reason ? `${s} (${i18n.t(`sequences.reason.${e.stopped_reason}`)})` : s;
    },

    datesText(e) {
      let s = i18n.ts('sequences.enrolledOn', { date: u.niceDate(e.enrolled_at) });
      if (e.next_send_at && (e.status === 'active' || e.status === 'paused')) {
        s += ` · ${i18n.ts('sequences.nextOn', { date: u.niceDate(e.next_send_at) })}`;
      }
      if (e.converted_at) {
        s += ` · ${i18n.ts('sequences.convertedOn', { date: u.niceDate(e.converted_at) })}`;
      }
      return s;
    },

    sendText(s) {
      if (s.status === 'sent') {
        return u.niceDate(s.sent_at);
      }
      const st = i18n.t(`sequences.send.${s.status}`);
      return s.skip_reason ? `${st} (${s.skip_reason})` : st;
    },

    async onAction(e, action) {
      if (!(await u.confirm(i18n.ts(`sequences.confirm.${action}`, { name: e.sequence_name })))) {
        return;
      }
      const out = await api('subAutomations', `/sequences/${e.sequence_id}/enrollments/${e.id}`, 'PUT', { action });
      // A restart of someone who can't be enrolled now changes nothing.
      if (action === 'restart' && out && out.enrolled === false) {
        u.toast(i18n.t('sequences.errCannotEnroll'), 'danger');
      } else {
        u.toast(i18n.t('globals.messages.done'));
      }
      await this.load();
    },

    async onMoveOpen(e) {
      const q = await api('subAutomations', `/sequences/${e.sequence_id}`);
      this.moveSteps = (q.steps || []).filter((st) => st.status !== 'archived');
      this.moveStep = 0;
      this.moving = e.id;
    },

    async onMove(e) {
      await api('subAutomations', `/sequences/${e.sequence_id}/enrollments/${e.id}`, 'PUT', { action: 'move', step_id: Number(this.moveStep) });
      this.moving = 0;
      u.toast(i18n.t('globals.messages.done'));
      await this.load();
    },

    async onEnroll() {
      const out = await api('subAutomations', `/sequences/${this.enrollSeq}/enrollments`, 'POST', { subscriber_ids: [this.subID] });
      if (out.enrolled && out.enrolled.length) {
        u.toast(i18n.t('sequences.enrolled'));
      } else {
        u.toast(i18n.t('sequences.errCannotEnroll'), 'danger');
      }
      this.enrollSeq = 0;
      await this.load();
    },
  };
}

document.addEventListener('alpine:init', () => {
  Alpine.data('subscriberAutomations', subscriberAutomations);
}, { once: true });
