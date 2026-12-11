// Fills a continuous run of hour/day buckets (UTC) so gaps show as zero.
export function fillBuckets(rows, hours, unit, key) {
  const step = unit === 'hour' ? 3600e3 : 86400e3
  const now = Date.now()
  const start = Math.floor((now - hours * 3600e3) / step) * step
  const byTime = new Map(rows.map((r) => [new Date(r.group[key]).getTime(), r]))
  const out = []
  for (let t = start; t <= now; t += step) out.push({ t, row: byTime.get(t) })
  return out
}

export function bucketLabel(t, unit) {
  const d = new Date(t)
  if (unit === 'hour') return d.toISOString().slice(11, 16)
  return d.toLocaleDateString('en', { month: 'short', day: 'numeric', timeZone: 'UTC' })
}
