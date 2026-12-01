import Alpine from 'alpinejs';
import { api, i18n } from '../main.js';
import * as u from '../utils.js';
import { lineChart } from '../charts.js';
import { withRange } from '../report-range.js';

// The sequence report: the date-range form (a GET reload), the chart of
// e-mails sent and conversions, and the enrollment table (filtered by
// status and last step sent).

const PER_PAGE = 20;

// bucket is a series point's chart key: its date (or hour).
const bucket = (p, interval) => (interval === 'hour' ? `${p.timestamp.slice(0, 13).replace('T', ' ')}:00` : p.timestamp.slice(0, 10));

function sequenceReport(seqID, from, to, { canSubs = false } = {}) {
  const steps = window._steps || [];
  return withRange({
    seqID,
    canSubs,
    rows: [],
    total: 0,
    page: 1,
    perPage: PER_PAGE,
    filter: { status: '', position: -1 },
    req: 0,

    niceDate: (d) => u.niceDate(d),

    async init() {
      this.chart();
      if (this.canSubs) {
        await this.load(1);
      }
    },

    // chart draws e-mails sent, with conversions dashed, per bucket.
    chart() {
      const r = window._report || {};
      const sent = new Map((r.sent_series || []).map((p) => [bucket(p, r.interval), p.count]));
      const conv = new Map((r.conversion_series || []).map((p) => [bucket(p, r.interval), p.count]));
      const keys = [...new Set([...sent.keys(), ...conv.keys()])].sort();
      lineChart('chart-report',
        keys.map((k) => ({ date: k, count: sent.get(k) || 0 })),
        keys.map((k) => ({ date: k, count: conv.get(k) || 0 })));
    },

    async load(page) {
      if (page < 1) {
        return;
      }
      const q = new URLSearchParams({ page, per_page: PER_PAGE });
      if (this.filter.status) {
        q.set('status', this.filter.status);
      }
      if (this.filter.position >= 0) {
        q.set('position', this.filter.position);
      }
      // A slower earlier response mustn't overwrite a newer one.
      this.req += 1;
      const req = this.req;
      const d = await api('report', `/sequences/${this.seqID}/enrollments?${q}`);
      if (req !== this.req) {
        return;
      }
      this.rows = d.results || [];
      this.total = d.total;
      this.page = page;
    },

    statusText(e) {
      const s = i18n.t(`sequences.enrollment.${e.status}`);
      return e.stopped_reason ? `${s} (${i18n.t(`sequences.reason.${e.stopped_reason}`)})` : s;
    },

    stepText(pos) {
      if (!pos) {
        return i18n.t('sequences.noStepYet');
      }
      const st = steps.find((s) => s.position === pos);
      return st ? `${pos}. ${st.subject}` : String(pos);
    },
  }, from, to);
}

document.addEventListener('alpine:init', () => {
  Alpine.data('sequenceReport', sequenceReport);
}, { once: true });
