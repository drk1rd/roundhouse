// Number and time formatting. Compact numbers: 1,284 / 12.9K / 4.2M.

const compact = new Intl.NumberFormat('en', { notation: 'compact', maximumFractionDigits: 1 })
const full = new Intl.NumberFormat('en')

export function num(n) {
  if (n == null || Number.isNaN(n)) return '-'
  return Math.abs(n) < 10000 ? full.format(Math.round(n)) : compact.format(n)
}

export function usd(n) {
  if (n == null || Number.isNaN(n)) return '-'
  if (n === 0) return '$0'
  const a = Math.abs(n)
  if (a >= 1000) return '$' + compact.format(n)
  if (a >= 1) return '$' + n.toFixed(2)
  if (a >= 0.01) return '$' + n.toFixed(3)
  return '$' + n.toPrecision(2)
}

export function pct(n) {
  if (n == null || Number.isNaN(n)) return '-'
  if (n === 0) return '0%'
  if (n < 0.001) return '<0.1%'
  return (n * 100).toFixed(n < 0.1 ? 1 : 0) + '%'
}

export function ms(n) {
  if (n == null || Number.isNaN(n)) return '-'
  if (n < 1) return '<1 ms'
  return n >= 1000 ? (n / 1000).toFixed(n >= 10000 ? 0 : 1) + ' s' : Math.round(n) + ' ms'
}

const dt = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'medium' })
export function when(t) {
  return t ? dt.format(new Date(t)) : '–'
}

export function ago(t) {
  const s = (Date.now() - new Date(t).getTime()) / 1000
  if (s < 60) return `${Math.max(0, Math.round(s))}s ago`
  if (s < 3600) return `${Math.round(s / 60)}m ago`
  if (s < 86400) return `${Math.round(s / 3600)}h ago`
  return `${Math.round(s / 86400)}d ago`
}

export function until(t) {
  const s = (new Date(t).getTime() - Date.now()) / 1000
  if (s <= 0) return 'now'
  if (s < 60) return `in ${Math.round(s)}s`
  if (s < 3600) return `in ${Math.round(s / 60)}m`
  return `in ${Math.round(s / 3600)}h`
}

// Range presets: [label, hours, bucket].
export const RANGES = [
  ['Last 24 hours', 24, 'hour'],
  ['Last 7 days', 24 * 7, 'day'],
  ['Last 30 days', 24 * 30, 'day'],
  ['Last 90 days', 24 * 90, 'day'],
]

export function rangeFrom(hours) {
  return new Date(Date.now() - hours * 3600 * 1000).toISOString()
}

// toCSV builds a CSV string; every cell is quoted, and cells that start with
// a formula character are prefixed so spreadsheets don't execute them.
export function toCSV(rows, cols) {
  const cell = (v) => {
    let s = v == null ? '' : String(v)
    if (/^[=+\-@\t\r]/.test(s)) s = "'" + s
    return '"' + s.replaceAll('"', '""') + '"'
  }
  return [cols.map((c) => cell(c.label)).join(','), ...rows.map((r) => cols.map((c) => cell(c.get(r))).join(','))].join('\n')
}

export function download(name, text) {
  const url = URL.createObjectURL(new Blob([text], { type: 'text/csv' }))
  const a = document.createElement('a')
  a.href = url
  a.download = name
  a.click()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}
