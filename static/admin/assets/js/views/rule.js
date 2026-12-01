import Alpine from 'alpinejs';
import { api, i18n } from '../main.js';
import * as u from '../utils.js';
import { conditionBuilder } from './conditions.js';
import { actionField, actionsFromJSON, actionsToJSON } from '../sequence-data.js';
import { nextKey } from '../conditions-json.js';
import { takes, triggerBody } from '../rule-json.js';
import { confirmCycle } from '../rule-data.js';

// The rule form: trigger (an event type and its filters), conditions,
// actions and the run limit; for a saved rule, "test against a
// subscriber" and its recent runs. Saving an enabled rule that closes a
// cycle with other rules and sequences asks first.

const formOf = (r) => ({
  name: r.name || '',
  enabled: !!r.enabled,
  max_runs_per_subscriber: r.max_runs_per_subscriber ?? 1,
  trigger_type: r.trigger_type || 'tag_added',
  trigger_list_id: r.trigger_list_id || 0,
  trigger_tag_id: r.trigger_tag_id || 0,
  trigger_sequence_id: r.trigger_sequence_id || 0,
  trigger_step_id: r.trigger_step_id || 0,
  trigger_campaign_id: r.trigger_campaign_id || 0,
  trigger_url: r.trigger_url || '',
});

const PER_PAGE = 20;

function ruleView(rule, { canManage = false, individualTracking = true, canSubs = false } = {}) {
  return {
    rule,
    form: formOf(rule),
    canManage,
    canSubs,
    cb: conditionBuilder({ individualTracking, sequences: true }),
    useCond: !!rule.conditions,
    actions: actionsFromJSON(rule.actions),
    steps: [],
    testEmail: '',
    test: null,
    runs: [],
    runsTotal: 0,
    runsPage: 0,

    t: (k) => i18n.t(k),
    ts: (k, p) => i18n.ts(k, p),
    niceDate: (d) => u.niceDate(d),

    async init() {
      this.cb.set(rule.conditions);
      if (!this.actions.length) {
        this.onAddAction();
      }
      await this.cb.load();
      if (this.form.trigger_sequence_id) {
        await this.loadSteps();
      }
      if (this.rule.id && this.canSubs) {
        await this.loadRuns(false);
      }
    },

    takes(field) {
      return takes(this.form.trigger_type, field);
    },

    async onSequence() {
      this.form.trigger_step_id = 0;
      await this.loadSteps();
    },

    async loadSteps() {
      this.steps = [];
      if (!this.form.trigger_sequence_id) {
        return;
      }
      const q = await api('rules', `/sequences/${this.form.trigger_sequence_id}`);
      this.steps = (q.steps || []).filter((st) => st.status !== 'archived');
    },

    onAddAction() {
      this.actions.push({ key: nextKey(), type: 'add_tag', target: 0 });
    },

    actionTargets(type) {
      switch (actionField(type)) {
        case 'tag_id':
          return this.cb.tags;
        case 'list_id':
          return this.cb.lists;
        case 'sequence_id':
          return this.cb.sequences.filter((s) => s.status !== 'archived');
        default:
          return [];
      }
    },

    async onSave() {
      let conditions = null;
      if (this.useCond) {
        conditions = this.cb.value();
        if (conditions === undefined) {
          return;
        }
      }
      const f = this.form;
      const body = {
        name: f.name,
        enabled: f.enabled,
        max_runs_per_subscriber: Number(f.max_runs_per_subscriber) || 0,
        ...triggerBody(f),
        conditions: conditions || null,
        actions: actionsToJSON(this.actions) || [],
      };
      if (body.enabled) {
        const confirmed = await confirmCycle('rules', { ...body, id: this.rule.id || 0 });
        if (confirmed === null) {
          return;
        }
        body.confirm_cycle = confirmed;
      }

      if (!this.rule.id) {
        const out = await api('rules', '/rules', 'POST', body);
        u.redirect(`/admin/automations/rules/${out.id}`, { message: i18n.ts('globals.messages.created', { name: out.name }) });
        return;
      }
      this.rule = await api('rules', `/rules/${this.rule.id}`, 'PUT', body);
      this.form = formOf(this.rule);
      u.toast(i18n.ts('globals.messages.updated', { name: this.rule.name }));
    },

    async onDelete() {
      if (!(await u.confirm(i18n.ts('rules.confirmDelete', { name: this.rule.name })))) {
        return;
      }
      await api('rules', `/rules/${this.rule.id}`, 'DELETE');
      u.redirect('/admin/automations/rules', { message: i18n.ts('globals.messages.deleted', { name: this.rule.name }) });
    },

    async loadRuns(more) {
      this.runsPage = more ? this.runsPage + 1 : 1;
      const d = await api('rules', `/rules/${this.rule.id}/runs?page=${this.runsPage}&per_page=${PER_PAGE}`);
      this.runs = more ? [...this.runs, ...d.results] : d.results;
      this.runsTotal = d.total;
    },

    async onTest() {
      this.test = await api('rules', `/rules/${this.rule.id}/test`, 'POST', { email: this.testEmail });
    },

    mark: (ok) => (ok ? '✓' : '✗'),

    lastEventText() {
      const e = this.test.last_event;
      if (!e) {
        return `– ${i18n.t('rules.testNoEvent')}`;
      }
      let s = i18n.ts('rules.testLastEvent', { date: u.niceDate(e.created_at) });
      if (e.before_enabled) {
        s += ` (${i18n.t('rules.testBeforeEnabled')})`;
      } else if (e.ran) {
        s += ` (${i18n.t(`rules.runStatus.${e.status}`)})`;
      }
      return `• ${s}`;
    },

    // condRows flattens an explained condition into indented rows.
    condRows(node) {
      const rows = [];
      const walk = (n, depth, key) => {
        rows.push({
          key, depth, matches: n.matches, label: this.condLabel(n),
        });
        (n.children || []).forEach((c, i) => walk(c, depth + 1, `${key}.${i}`));
      };
      walk(node, 0, '0');
      return rows;
    },

    // condLabel describes a condition node: a group, or a leaf with its
    // object's name.
    condLabel(n) {
      if (n.group) {
        return i18n.t({ all: 'conditions.all', any: 'conditions.any', not: 'conditions.none' }[n.group]);
      }
      const l = n.node || {};
      if (!l.type) {
        return JSON.stringify(l);
      }
      const name = (list, id) => {
        const o = list.find((x) => x.id === id);
        return o ? o.name : `#${id}`;
      };
      let obj = '';
      if (l.tag_id) {
        obj = name(this.cb.tags, l.tag_id);
      } else if (l.list_id) {
        obj = name(this.cb.lists, l.list_id);
      } else if (l.sequence_id) {
        obj = name(this.cb.sequences, l.sequence_id);
      } else if (l.campaign_id) {
        obj = name(this.cb.campaigns, l.campaign_id);
      } else if (l.key) {
        obj = `${l.key} ${l.op || ''} ${l.value === undefined ? '' : JSON.stringify(l.value)}`.trim();
      } else if (l.days) {
        obj = `${l.op} ${l.days}`;
      }
      return obj ? `${i18n.t(`conditions.t.${l.type}`)}: ${obj}` : i18n.t(`conditions.t.${l.type}`);
    },
  };
}

document.addEventListener('alpine:init', () => {
  Alpine.data('ruleView', ruleView);
}, { once: true });
