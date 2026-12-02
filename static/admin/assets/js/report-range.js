// The date range of a report form (static/admin/partials/analytics-date-range.html):
// from, to, fromLocal, toLocal, rangeLabel and onDateRange, as upstream's
// analytics page has them (views/analytics.js). from and to are absolute
// timestamps (the form's hidden inputs); the date inputs edit them in the
// browser's time zone. The form submits (GET) on a preset.

const pad = (n) => String(n).padStart(2, '0');

// label formats a timestamp in the browser's time zone: YYYY-MM-DD HH:MM.
const label = (s) => {
  const d = new Date(s);
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
};

// presetRange returns [from, to] (ISO timestamps) for "the last amount
// units" ending now.
export function presetRange(amount, unit, now = new Date()) {
  const to = new Date(now);
  to.setUTCSeconds(0, 0);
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
  return [from.toISOString(), to.toISOString()];
}

// reportRange is the Alpine state for the date range partial.
export function reportRange(from, to) {
  return {
    from,
    to,
    submitting: false,

    get fromLocal() { return this.from ? label(this.from).replace(' ', 'T') : ''; },
    set fromLocal(v) { this.from = v ? new Date(v).toISOString() : ''; },
    get toLocal() { return this.to ? label(this.to).replace(' ', 'T') : ''; },
    set toLocal(v) { this.to = v ? new Date(v).toISOString() : ''; },

    get rangeLabel() {
      return [this.from, this.to].map((v) => (v ? label(v) : '…')).join(' – ');
    },

    onDateRange(amount, unit) {
      [this.from, this.to] = presetRange(amount, unit);
      this.$refs.dates.hidePopover();
      this.$nextTick(() => this.$root.querySelector('form').requestSubmit());
    },
  };
}

// withRange adds the date range state to an Alpine component (keeping the
// getters and setters, which a spread would freeze).
export function withRange(component, from, to) {
  const base = reportRange(from, to);
  return Object.defineProperties(component, Object.getOwnPropertyDescriptors(base));
}
