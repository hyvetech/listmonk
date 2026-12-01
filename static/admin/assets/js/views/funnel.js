import Alpine from 'alpinejs';
import { i18n } from '../main.js';
import { conditionBuilder } from './conditions.js';
import { nextKey } from '../conditions-json.js';
import { withRange } from '../report-range.js';
import {
  parseStages, formatStages, duration, MAX_STAGES,
} from '../funnel-stages.js';

// The funnel report: build a path of stages; submitting reloads the page
// with ?stages= (so a funnel can be bookmarked or shared) and its results.

function funnelReport(stagesParam, from, to) {
  return withRange({
    stages: parseStages(stagesParam, nextKey),
    results: window._funnel || [],
    cb: conditionBuilder({ sequences: true }),

    async init() {
      // Through the component (Alpine's proxy), so the pickers update.
      try {
        await this.cb.load();
      } catch { /* api() has shown the error. */ }
    },

    objects(type) {
      switch (type) {
        case 'list':
          return this.cb.lists;
        case 'tag':
          return this.cb.tags;
        case 'clicked':
          return this.cb.campaigns;
        default:
          return this.cb.sequences;
      }
    },

    onAdd() {
      if (this.stages.length < MAX_STAGES) {
        this.stages.push({ key: nextKey(), type: 'tag', id: 0 });
      }
    },

    complete() {
      return this.stages.every((s) => s.id > 0);
    },

    stagesParam() {
      return formatStages(this.stages);
    },

    onSubmit(e) {
      if (!this.complete()) {
        e.preventDefault();
        return;
      }
      this.submitting = true;
    },

    stageText(r) {
      const o = this.objects(r.type).find((x) => x.id === r.id);
      return `${i18n.t(`funnel.stage.${r.type}`)}: ${o ? o.name : `#${r.id}`}`;
    },

    pct: (v) => `${(100 * v).toFixed(1)}%`,
    duration,
  }, from, to);
}

document.addEventListener('alpine:init', () => {
  Alpine.data('funnelReport', funnelReport);
}, { once: true });
