const numberFormat = new Intl.NumberFormat('en-US');

export const formatNumber = (n: number) => numberFormat.format(n);

export const formatPercent = (share: number, digits = 1) => `${(share * 100).toFixed(digits)}%`;

export const hours = (seconds: number) => seconds / 3600;

export function formatHours(seconds: number): string {
  const h = hours(seconds);
  return h >= 100 ? `${h.toFixed(0)}h` : `${h.toFixed(1)}h`;
}

export function formatDate(iso: string): string {
  return new Date(iso).toLocaleString('en-US', { dateStyle: 'medium', timeStyle: 'short' });
}

/** Wait-time color bands used by the process map and its legend. */
export const WAIT_BANDS = [
  { max: 8, color: '#16a34a', label: 'under 8h' },
  { max: 24, color: '#ca8a04', label: '8–24h' },
  { max: 48, color: '#ea580c', label: '24–48h' },
  { max: Infinity, color: '#dc2626', label: 'over 48h' },
];

export function waitColor(waitHours: number): string {
  return (WAIT_BANDS.find((b) => waitHours < b.max) ?? WAIT_BANDS[WAIT_BANDS.length - 1]).color;
}
