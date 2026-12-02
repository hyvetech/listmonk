import Chart from 'chart.js/auto';
import { chartThemeColor, lineTooltip } from '../charts.js';
import { syncTimeZone } from '../tz-cookie.js';

// fork: the dashboard (static/admin/partials/dashboard-fork.html). The
// server buckets the range in the browser's time zone (tz-cookie.js).

syncTimeZone();

// The server card opens from the health panel's Server row.
document.querySelector('[data-open-server]')?.addEventListener('click', () => {
  document.getElementById('server')?.setAttribute('open', '');
});

// Chart series per tab: the count kinds drawn (stacked bars).
const TABS = {
  sent: [['broadcast', 'primary'], ['sequence', '#41AC9C']],
  opens: [['unique_opens', 'primary'], ['opens', '#FFB50D']],
  bounces: [['bounces', '#ee7d5b'], ['complaints', '#d44']],
  subscribers: [['subscribed', '#41AC9C'], ['unsubscribed', '#ee7d5b']],
  clicks: [['clicks', 'primary']],
};

const data = window._dashChart || { bucket: 'day', buckets: [], values: {} };
const canvas = document.getElementById('chart-dash');
let chart;

// label formats a bucket start ("2006-01-02 15:04", local) for its unit.
function label(b) {
  const [date, time] = b.split(' ');
  const d = new Date(`${date}T${time}:00`);
  switch (data.bucket) {
    case 'hour':
      return d.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' });
    case 'month':
      return d.toLocaleDateString(undefined, { month: 'short', year: 'numeric' });
    default:
      return d.toLocaleDateString(undefined, { day: 'numeric', month: 'short' });
  }
}

function draw(tab) {
  if (!canvas) {
    return;
  }
  const names = JSON.parse(canvas.dataset.labels || '{}');
  const kinds = TABS[tab] || TABS.sent;
  // Stacked for parts of a whole (sent); side by side otherwise.
  const stacked = tab === 'sent';

  const datasets = kinds.map(([kind, color]) => {
    const c = color === 'primary' ? (chartThemeColor('primary') || '#0055d4') : color;
    return {
      label: names[kind] || kind,
      data: data.values[kind] || [],
      backgroundColor: c,
      borderColor: c,
      borderRadius: 3,
      maxBarThickness: 28,
    };
  });

  // A bar more than 10 times the next tallest would flatten the rest:
  // cap the axis and print the cut-off bars' totals on them.
  const totals = data.buckets.map((_, i) => datasets.reduce((n, d) => (stacked ? n + (d.data[i] || 0) : Math.max(n, d.data[i] || 0)), 0));
  const sorted = [...totals].sort((a, b) => b - a);
  const cap = sorted[1] > 0 && sorted[0] > 10 * sorted[1] ? Math.ceil(sorted[1] * 1.5) : undefined;

  if (chart) {
    chart.destroy();
  }
  chart = new Chart(canvas, {
    type: 'bar',
    data: { labels: data.buckets.map(label), datasets },
    options: {
      responsive: true,
      maintainAspectRatio: false,
      interaction: { intersect: false, mode: 'index' },
      plugins: {
        legend: { display: datasets.length > 1, position: 'bottom', labels: { boxWidth: 10, boxHeight: 10 } },
        tooltip: { ...lineTooltip((item) => data.buckets[item.dataIndex].replace(' ', 'T'), data.bucket === 'hour' ? 'hour' : 'day') },
      },
      scales: {
        x: {
          stacked,
          grid: { display: false },
          border: { display: false },
          ticks: { font: { size: 10 }, color: chartThemeColor('muted-foreground'), maxRotation: 0, autoSkip: true },
        },
        y: { stacked, max: cap, grid: { display: false }, border: { display: false }, ticks: { precision: 0 }, beginAtZero: true },
      },
    },
    plugins: [cappedLabels(totals, cap)],
  });
  canvas.dataset.tab = tab;
}

// cappedLabels prints the total on each bar cut off by the axis cap.
function cappedLabels(totals, cap) {
  return {
    id: 'cappedLabels',
    afterDatasetsDraw(c) {
      if (!cap) {
        return;
      }
      const { ctx, chartArea, scales } = c;
      ctx.save();
      ctx.font = '600 11px Geist, sans-serif';
      ctx.fillStyle = chartThemeColor('foreground');
      ctx.textAlign = 'center';
      totals.forEach((n, i) => {
        if (n > cap) {
          ctx.fillText(`${new Intl.NumberFormat().format(n)} ▲`, scales.x.getPixelForValue(i), chartArea.top + 12);
        }
      });
      ctx.restore();
    },
  };
}

document.querySelectorAll('.dash-chart-tabs [data-series]').forEach((btn) => {
  btn.addEventListener('click', () => {
    document.querySelectorAll('.dash-chart-tabs [data-series]').forEach((b) => b.setAttribute('aria-selected', String(b === btn)));
    draw(btn.dataset.series);
  });
});

draw('sent');
