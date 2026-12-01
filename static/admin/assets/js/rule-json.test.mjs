import { test, expect } from 'bun:test';
import { takes, triggerBody } from './rule-json.js';

test('takes: filter fields per event type', () => {
  expect(takes('tag_added', 'trigger_tag_id')).toBe(true);
  expect(takes('tag_added', 'trigger_list_id')).toBe(false);
  expect(takes('link_clicked', 'trigger_url')).toBe(true);
  expect(takes('email_opened', 'trigger_url')).toBe(false);
  expect(takes('nope', 'trigger_tag_id')).toBe(false);
});

test('triggerBody keeps the type\'s filters and clears the rest', () => {
  const f = {
    trigger_type: 'link_clicked', trigger_list_id: 4, trigger_tag_id: '7', trigger_sequence_id: 2,
    trigger_step_id: 3, trigger_campaign_id: '9', trigger_url: '  https://x.test/a ',
  };
  expect(triggerBody(f)).toEqual({
    trigger_type: 'link_clicked', trigger_list_id: 0, trigger_tag_id: 0, trigger_sequence_id: 0,
    trigger_step_id: 0, trigger_campaign_id: 9, trigger_url: 'https://x.test/a',
  });
  expect(triggerBody({ ...f, trigger_type: 'step_sent' })).toMatchObject({
    trigger_sequence_id: 2, trigger_step_id: 3, trigger_campaign_id: 0, trigger_url: '',
  });
  expect(triggerBody({ trigger_type: 'tag_added' })).toMatchObject({ trigger_tag_id: 0, trigger_url: '' });
  // No campaign: no URL.
  expect(triggerBody({ ...f, trigger_campaign_id: 0 })).toMatchObject({ trigger_campaign_id: 0, trigger_url: '' });
});
