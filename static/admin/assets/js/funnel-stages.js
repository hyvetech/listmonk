// Funnel paths as the report's ?stages= reads them ("type:id,...").

export const MIN_STAGES = 2;
export const MAX_STAGES = 6;

// parseStages reads a path into editor rows (empty or malformed: two
// blank stages).
export function parseStages(s, nextKey) {
  const rows = String(s || '').split(',').map((p) => {
    const [type, id] = p.trim().split(':');
    return { key: nextKey(), type, id: Number(id) || 0 };
  }).filter((r) => r.type && r.id > 0);
  while (rows.length < MIN_STAGES) {
    rows.push({ key: nextKey(), type: rows.length ? 'tag' : 'list', id: 0 });
  }
  return rows.slice(0, MAX_STAGES);
}

// formatStages writes editor rows as a path.
export const formatStages = (rows) => rows.map((r) => `${r.type}:${Number(r.id)}`).join(',');

// duration is seconds as a short duration ("3d 4h", "12m").
export function duration(sec) {
  const s = Math.round(Number(sec) || 0);
  const d = Math.floor(s / 86400);
  const h = Math.floor((s % 86400) / 3600);
  const m = Math.floor((s % 3600) / 60);
  if (d) {
    return h ? `${d}d ${h}h` : `${d}d`;
  }
  if (h) {
    return m ? `${h}h ${m}m` : `${h}h`;
  }
  return m ? `${m}m` : `${s}s`;
}
