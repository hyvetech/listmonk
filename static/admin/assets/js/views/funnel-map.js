import Alpine from 'alpinejs';
import { i18n } from '../main.js';
import { mapText, nodeIDOf } from '../funnel-map-text.js';

// The funnel map: the brand's lists, tags, rules and sequences drawn with
// Mermaid (loaded only on this page), loops highlighted; clicking a node
// opens its page.

const URLS = {
  list: (id) => `/admin/lists/${id}`,
  tag: () => '/admin/subscribers/tags',
  campaign: (id) => `/admin/campaigns/${id}`,
  rule: (id) => `/admin/automations/rules/${id}`,
  sequence: (id) => `/admin/automations/sequences/${id}`,
};

function label(n) {
  const kind = i18n.t(`funnel.kind.${n.kind}`);
  const lines = [`${kind}: ${n.name}`];
  switch (n.kind) {
    case 'list':
    case 'tag':
      lines.push(i18n.ts('funnel.subscribers', { num: n.count }));
      break;
    case 'sequence':
      lines.push(i18n.ts('funnel.inSequence', { num: n.count, converted: n.count2 }));
      if (n.status !== 'active') {
        lines.push(i18n.t(`sequences.status.${n.status}`));
      }
      break;
    case 'rule':
      lines.push(i18n.ts('rules.numRuns', { num: n.count }));
      if (n.status === 'disabled') {
        lines.push(i18n.t('rules.disabled'));
      }
      break;
    default:
  }
  return lines;
}

// ACTIONS are the action types (an edge's label is an action or an event).
const ACTIONS = new Set(['add_tag', 'remove_tag', 'enroll_in_sequence', 'stop_sequence', 'add_to_list', 'remove_from_list']);

function edgeLabel(e) {
  return i18n.t(ACTIONS.has(e.label) ? `sequences.action.${e.label}` : `rules.event.${e.label}`);
}

function funnelMap() {
  const m = window._funnelMap;
  return {
    loops: !!m && (m.nodes || []).some((n) => n.loop),
    empty: !!m && !(m.nodes || []).length,
    failed: false,

    async init() {
      if (!m || this.empty) {
        return;
      }
      // The admin's theme: chosen (localStorage) or the system's.
      const chosen = localStorage.getItem('theme');
      const dark = chosen ? chosen === 'dark' : window.matchMedia('(prefers-color-scheme: dark)').matches;
      const el = this.$refs.diagram;
      try {
        const { default: mermaid } = await import('mermaid');
        mermaid.initialize({
          startOnLoad: false,
          securityLevel: 'strict',
          theme: dark ? 'dark' : 'default',
          flowchart: { useMaxWidth: false },
          maxTextSize: 500000,
          maxEdges: 5000,
        });
        const { svg } = await mermaid.render('funnel-map-svg', mapText(m, { label, edgeLabel }));
        el.innerHTML = svg;
      } catch (err) {
        this.failed = true;
        document.getElementById('funnel-map-svg')?.remove();
        // eslint-disable-next-line no-console
        console.error(err);
        return;
      }

      // Clicking a node opens its page (Mermaid's own click handlers are
      // off in strict mode).
      const byID = new Map((m.nodes || []).map((n) => [n.id, n]));
      el.querySelectorAll('g.node').forEach((g) => {
        const n = byID.get(nodeIDOf(g.dataset.id, g.id));
        if (!n || !URLS[n.kind]) {
          return;
        }
        g.style.cursor = 'pointer';
        g.setAttribute('role', 'link');
        g.setAttribute('tabindex', '0');
        g.addEventListener('keydown', (ev) => {
          if (ev.key === 'Enter') {
            window.location.href = URLS[n.kind](n.obj_id);
          }
        });
        g.setAttribute('data-testid', 'funnel-map-node');
        g.addEventListener('click', () => { window.location.href = URLS[n.kind](n.obj_id); });
      });
    },
  };
}

document.addEventListener('alpine:init', () => {
  Alpine.data('funnelMap', funnelMap);
}, { once: true });
