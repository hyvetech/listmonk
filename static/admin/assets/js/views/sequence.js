import Alpine from 'alpinejs';
import { api, i18n } from '../main.js';
import * as u from '../utils.js';
import { conditionBuilder } from './conditions.js';
import {
  isDoubleOptin, actionField, actionsFromJSON, actionsToJSON,
} from '../sequence-data.js';
import { nextKey } from '../conditions-json.js';

// The sequence builder: settings (with entry and exit conditions and the
// goal), and the timeline of steps. Step e-mails are edited in the
// campaign editor. Changes to steps reload the page.

const settingsOf = (q) => ({
  name: q.name,
  description: q.description,
  list_id: q.list_id,
  trigger: q.trigger,
  trigger_tag_id: q.trigger_tag_id,
  allow_reentry: q.allow_reentry,
  on_resubscribe: q.on_resubscribe,
  stop_on_goal: q.stop_on_goal,
  send_window_start: q.send_window_start,
  send_window_end: q.send_window_end,
  timezone: q.timezone,
  skip_weekends: q.skip_weekends,
});

function sequenceView(seq, { canManage = false, individualTracking = true, testEmail = '' } = {}) {
  const cb = () => conditionBuilder({ individualTracking, sequences: true });

  return {
    seq,
    form: settingsOf(seq),
    canManage,
    lists: [],
    tags: [],
    problems: [],
    useWindow: !!seq.send_window_start,
    timezones: typeof Intl.supportedValuesOf === 'function' ? Intl.supportedValuesOf('timeZone') : [],
    cbs: {
      entry: cb(), exit: cb(), goal: cb(), step: cb(),
    },
    use: {
      entry: !!seq.entry_conditions,
      exit: !!seq.exit_conditions,
      goal: !!seq.goal,
      step: false,
    },
    step: {},
    test: { campaignID: 0, email: testEmail },
    actions: [],
    activation: { enroll_existing: false, stagger_hours: 24, resume: 'now' },

    get readOnly() {
      return !this.canManage || this.seq.status === 'archived';
    },

    t: (k) => i18n.t(k),
    ts: (k, p) => i18n.ts(k, p),

    async init() {
      this.cbs.entry.set(seq.entry_conditions);
      this.cbs.exit.set(seq.exit_conditions);
      this.cbs.goal.set(seq.goal);

      // One load for every builder (and the settings) on the page.
      const first = this.cbs.entry;
      await first.load();
      this.lists = first.lists;
      this.tags = first.tags;
      for (const b of [this.cbs.exit, this.cbs.goal, this.cbs.step]) {
        Object.assign(b, {
          tags: first.tags, lists: first.lists, campaigns: first.campaigns, sequences: first.sequences, loaded: true,
        });
      }
    },

    isDoubleOptin(id) {
      return isDoubleOptin(this.lists, id);
    },

    statusLabel(s) {
      return i18n.t(`sequences.status.${s}`);
    },

    // delayText is "Wait 2 days" (from enrollment for the first step).
    delayText(st) {
      const first = st.position === 1;
      if (!st.delay_value) {
        return i18n.t(first ? 'sequences.immediately' : 'sequences.rightAfter');
      }
      const unit = i18n.t(`sequences.unit.${st.delay_unit}`);
      return i18n.ts(first ? 'sequences.waitFirst' : 'sequences.wait', { num: st.delay_value, unit });
    },

    problemText(p) {
      const st = (this.seq.steps || []).find((x) => x.id === p.step_id);
      const where = st ? i18n.ts('sequences.problemStep', { num: st.position, subject: st.subject }) : '';
      return `${where}${p.field}: ${p.reason}`;
    },

    // condValue returns a condition to save: null when unused, undefined
    // (don't save) when its JSON is invalid.
    condValue(name) {
      if (!this.use[name]) {
        return null;
      }
      const v = this.cbs[name].value();
      return v === undefined ? undefined : (v || null);
    },

    async onSave() {
      const conds = {
        entry_conditions: this.condValue('entry'),
        exit_conditions: this.condValue('exit'),
        goal: this.condValue('goal'),
      };
      if (Object.values(conds).includes(undefined)) {
        return;
      }
      const f = this.form;
      const body = {
        ...f,
        ...conds,
        list_id: Number(f.list_id),
        trigger_tag_id: f.trigger === 'tag_added' ? Number(f.trigger_tag_id) : 0,
        send_window_start: this.useWindow ? f.send_window_start : '',
        send_window_end: this.useWindow ? f.send_window_end : '',
      };
      const out = await api('sequences', `/sequences/${this.seq.id}`, 'PUT', body);
      this.seq = { ...out, steps: this.seq.steps };
      this.problems = [];
      u.toast(i18n.ts('globals.messages.updated', { name: out.name }));
    },

    // Activating asks whether to enroll the list's current subscribers;
    // resuming, what to do with e-mails that fell due while paused.
    async onStatus(status) {
      if (status === 'active') {
        this.problems = await api('sequences', `/sequences/${this.seq.id}/problems`);
        if (this.problems.length) {
          return;
        }
        this.activation = { enroll_existing: false, stagger_hours: 24, resume: 'now' };
        this.$refs.activateDialog.showModal();
        return;
      }
      if (status === 'archived' && !(await u.confirm(i18n.t('sequences.confirmArchive')))) {
        return;
      }
      await this.setStatus({ status });
    },

    async onActivate() {
      const a = this.activation;
      const resuming = this.seq.status === 'paused';
      const out = await api('sequences', `/sequences/${this.seq.id}/status`, 'PUT',
        resuming ? { status: 'active', shift: a.resume === 'shift' } : { status: 'active' });
      // Close first: the dialog's labels follow the status.
      this.$refs.activateDialog.close();
      this.seq = out;
      u.toast(i18n.ts('globals.messages.statusChanged', { name: out.name, status: this.statusLabel(out.status) }));
      if (!resuming && a.enroll_existing) {
        await api('sequences', `/sequences/${this.seq.id}/enrollments`, 'POST', {
          existing: true, stagger_hours: Number(a.stagger_hours) || 0,
        });
        u.toast(i18n.t('sequences.enrollingExisting'));
      }
    },

    async setStatus(body) {
      const out = await api('sequences', `/sequences/${this.seq.id}/status`, 'PUT', body);
      this.seq = out;
      u.toast(i18n.ts('globals.messages.statusChanged', { name: out.name, status: this.statusLabel(out.status) }));
      return out;
    },

    async onDelete() {
      if (!(await u.confirm(i18n.ts('sequences.confirmDelete', { name: this.seq.name })))) {
        return;
      }
      await api('sequences', `/sequences/${this.seq.id}`, 'DELETE');
      u.redirect('/admin/automations/sequences', { message: i18n.ts('globals.messages.deleted', { name: this.seq.name }) });
    },

    stepIsFirst() {
      if (this.step.id) {
        return this.step.position === 1;
      }
      return this.step.position === 1 || !(this.seq.steps || []).length;
    },

    // onNewStep opens the step dialog to insert a step at position (0:
    // at the end).
    onNewStep(position) {
      this.step = {
        id: 0, subject: '', delay_value: (this.seq.steps || []).length ? 1 : 0, delay_unit: 'days', position,
      };
      this.$refs.stepDialog.showModal();
    },

    // onTestOpen opens the test dialog for a step's e-mail.
    onTestOpen(st) {
      this.test.campaignID = st.campaign_id;
      this.$refs.testDialog.showModal();
    },

    // onTestSend sends a test of the step's e-mail through the campaign test
    // endpoint, with the e-mail as it's saved (as the campaign editor does).
    async onTestSend() {
      const c = await api('stepTest', `/campaigns/${this.test.campaignID}`);
      await api('stepTest', `/campaigns/${c.id}/test`, 'POST', {
        name: c.name,
        subject: c.subject,
        lists: (c.lists || []).map((l) => l.id),
        from_email: c.from_email,
        messenger: c.messenger,
        type: 'regular', // as the campaign editor sends it
        tags: c.tags,
        headers: c.headers,
        attribs: c.attribs,
        template_id: c.template_id,
        content_type: c.content_type,
        body: c.body,
        body_source: c.body_source,
        altbody: c.altbody,
        archive_meta: {},
        id: c.id,
        subscribers: [this.test.email.trim()],
      });
      this.$refs.testDialog.close();
      u.toast(i18n.t('campaigns.testSent'));
    },

    onEditStep(st) {
      this.step = {
        id: st.id, delay_value: st.delay_value, delay_unit: st.delay_unit, position: st.position, paused: st.status === 'paused',
      };
      this.use.step = !!st.send_conditions;
      this.cbs.step.set(st.send_conditions);
      this.actions = actionsFromJSON(st.on_send_actions);
      this.$refs.stepDialog.showModal();
    },

    onAddAction() {
      this.actions.push({ key: nextKey(), type: 'add_tag', target: 0 });
    },

    // actionTargets are what an action of the type can act on.
    actionTargets(type) {
      switch (actionField(type)) {
        case 'tag_id':
          return this.tags;
        case 'list_id':
          return this.lists;
        case 'sequence_id':
          return this.cbs.entry.sequences;
        default:
          return [];
      }
    },

    async onSaveStep() {
      const s = this.step;
      if (!s.id) {
        await api('sequences', `/sequences/${this.seq.id}/steps`, 'POST', {
          subject: s.subject, delay_value: Number(s.delay_value) || 0, delay_unit: s.delay_unit, position: s.position,
        });
        u.reload({ message: i18n.ts('globals.messages.created', { name: s.subject }) });
        return;
      }

      const cond = this.condValue('step');
      if (cond === undefined) {
        return;
      }
      await api('sequences', `/sequences/${this.seq.id}/steps/${s.id}`, 'PUT', {
        delay_value: Number(s.delay_value) || 0,
        delay_unit: s.delay_unit,
        status: s.paused ? 'paused' : 'active',
        send_conditions: cond,
        on_send_actions: actionsToJSON(this.actions),
      });
      u.reload({ message: i18n.t('sequences.stepSaved') });
    },

    // neighbour is the nearest step before (dir -1) or after (1) st that
    // isn't archived (archived steps keep their place), or null.
    neighbour(st, dir) {
      const steps = this.seq.steps || [];
      for (let j = steps.findIndex((x) => x.id === st.id) + dir; j >= 0 && j < steps.length; j += dir) {
        if (steps[j].status !== 'archived') {
          return steps[j];
        }
      }
      return null;
    },

    // onMove swaps st with its neighbour (every step is sent in the new
    // order, as the API takes the whole order).
    async onMove(st, dir) {
      const other = this.neighbour(st, dir);
      if (!other) {
        return;
      }
      const ids = this.seq.steps.map((x) => {
        if (x.id === st.id) {
          return other.id;
        }
        return x.id === other.id ? st.id : x.id;
      });
      this.seq = { ...this.seq, ...(await api('sequences', `/sequences/${this.seq.id}/steps`, 'PUT', { ids })) };
    },

    async onDeleteStep(st) {
      const msg = st.sends > 0 ? 'sequences.confirmArchiveStep' : 'sequences.confirmDeleteStep';
      if (!(await u.confirm(i18n.ts(msg, { subject: st.subject })))) {
        return;
      }
      const out = await api('sequences', `/sequences/${this.seq.id}/steps/${st.id}`, 'DELETE');
      u.reload({ message: i18n.t(out.archived ? 'sequences.stepArchived' : 'sequences.stepDeleted') });
    },
  };
}

document.addEventListener('alpine:init', () => {
  Alpine.data('sequenceView', sequenceView);
}, { once: true });
