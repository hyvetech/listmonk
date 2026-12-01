// The date range of a report form (static/admin/partials/analytics-date-range.html):
// from, to, rangeLabel and onDateRange, as upstream's analytics page has
// them (views/analytics.js). The form submits (GET) on a preset.

const localDate = (date) => new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 16);

// presetRange returns [from, to] for "the last amount units" ending now.
export function presetRange(amount, unit, now = new Date()) {
  const to = new Date(now);
  const from = new Date(to);
  if (unit === 'month') {
    // Clamp to the last day when the target month is short.
    from.setDate(1);
    from.setMonth(from.getMonth() - amount);
    const lastDay = new Date(from.getFullYear(), from.getMonth() + 1, 0).getDate();
    from.setDate(Math.min(to.getDate(), lastDay));
  } else if (unit === 'day') {
    from.setDate(from.getDate() - amount);
  } else {
    from.setTime(from.getTime() - amount * 60 * 60 * 1000);
  }
  return [localDate(from), localDate(to)];
}

// reportRange is the Alpine state for the date range partial.
export function reportRange(from, to) {
  return {
    from,
    to,
    submitting: false,

    get rangeLabel() {
      return [this.from, this.to].map((v) => (v ? v.slice(0, 16).replace('T', ' ') : '…')).join(' – ');
    },

    onDateRange(amount, unit) {
      [this.from, this.to] = presetRange(amount, unit);
      this.$refs.dates.hidePopover();
      this.$nextTick(() => this.$root.querySelector('form').requestSubmit());
    },
  };
}

// withRange adds the date range state to an Alpine component (keeping
// rangeLabel a getter, which a spread would freeze).
export function withRange(component, from, to) {
  const base = reportRange(from, to);
  return Object.defineProperties(component, Object.getOwnPropertyDescriptors(base));
}
