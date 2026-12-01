// Pure helpers for rule JSON (tested in rule-json.test.mjs).

// FILTERS are the trigger filter fields each event type takes.
export const FILTERS = {
  subscribed: ['trigger_list_id'],
  confirmed: ['trigger_list_id'],
  unsubscribed: ['trigger_list_id'],
  tag_added: ['trigger_tag_id'],
  tag_removed: ['trigger_tag_id'],
  link_clicked: ['trigger_campaign_id', 'trigger_url'],
  email_opened: ['trigger_campaign_id'],
  step_sent: ['trigger_sequence_id', 'trigger_step_id'],
  sequence_entered: ['trigger_sequence_id'],
  sequence_completed: ['trigger_sequence_id'],
  sequence_converted: ['trigger_sequence_id'],
  sequence_exited: ['trigger_sequence_id'],
};

const FILTER_FIELDS = ['trigger_list_id', 'trigger_tag_id', 'trigger_sequence_id', 'trigger_step_id', 'trigger_campaign_id', 'trigger_url'];

// takes reports whether event type takes filter field.
export const takes = (type, field) => (FILTERS[type] || []).includes(field);

// triggerBody returns the trigger fields to save: the type's filters, the
// others cleared.
export function triggerBody(f) {
  const out = { trigger_type: f.trigger_type };
  for (const k of FILTER_FIELDS) {
    if (k === 'trigger_url') {
      // A URL only with a campaign (it's a link of that e-mail).
      out[k] = takes(f.trigger_type, k) && Number(f.trigger_campaign_id) ? (f[k] || '').trim() : '';
    } else {
      out[k] = takes(f.trigger_type, k) ? Number(f[k]) || 0 : 0;
    }
  }
  return out;
}
