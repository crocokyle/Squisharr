export const DEFAULT_MAX_RATIO = 0.98;
export const BEST_RATIO = 0.01; // 99% squished

type RGB = [number, number, number];

const HEATMAP_STOPS: { t: number; rgb: RGB }[] = [
  { t: 0.0, rgb: [52, 211, 153] },  // emerald-400 (#34d399) at -99%
  { t: 0.45, rgb: [250, 204, 21] }, // yellow-400 (#facc15)
  { t: 0.75, rgb: [251, 146, 60] }, // orange-400 (#fb923c)
  { t: 1.0, rgb: [248, 113, 113] }, // red-400 (#f87171) at >= max_size_ratio
];

export function computeSquishHeatmapColor(ratio: number, maxRatio = DEFAULT_MAX_RATIO): string {
  const worst = maxRatio > BEST_RATIO ? maxRatio : DEFAULT_MAX_RATIO;
  const denom = Math.max(0.01, worst - BEST_RATIO);
  const t = Math.min(1, Math.max(0, (ratio - BEST_RATIO) / denom));

  for (let i = 0; i < HEATMAP_STOPS.length - 1; i++) {
    const a = HEATMAP_STOPS[i];
    const b = HEATMAP_STOPS[i + 1];
    if (t <= b.t) {
      const u = (t - a.t) / (b.t - a.t);
      const r = Math.round(a.rgb[0] + (b.rgb[0] - a.rgb[0]) * u);
      const g = Math.round(a.rgb[1] + (b.rgb[1] - a.rgb[1]) * u);
      const bl = Math.round(a.rgb[2] + (b.rgb[2] - a.rgb[2]) * u);
      return `rgb(${r}, ${g}, ${bl})`;
    }
  }
  const last = HEATMAP_STOPS[HEATMAP_STOPS.length - 1].rgb;
  return `rgb(${last[0]}, ${last[1]}, ${last[2]})`;
}

export interface SquishDisplay {
  hasRatio: boolean;
  shrunk: boolean;
  pctText: string;
  pctColor?: string;
  titleText: string;
}

export function formatSquishDisplay(ratio?: number, maxRatio = DEFAULT_MAX_RATIO): SquishDisplay {
  const hasRatio = typeof ratio === 'number' && ratio > 0;
  if (!hasRatio) {
    return {
      hasRatio: false,
      shrunk: false,
      pctText: '…',
      titleText: 'Measuring live space saved',
    };
  }
  const shrunk = ratio <= 1;
  const squishedPct = Math.round((1 - ratio) * 100);
  const grewPct = Math.round((ratio - 1) * 100);
  const pctText = shrunk ? (squishedPct > 0 ? `-${squishedPct}%` : '0%') : `+${grewPct}%`;
  const pctColor = computeSquishHeatmapColor(ratio, maxRatio);
  const titleText = shrunk
    ? `Live space saved: ${squishedPct}% squished (${Math.round(ratio * 100)}% of original size · max ${Math.round(maxRatio * 100)}%)`
    : `Live size increase: +${grewPct}% larger (${Math.round(ratio * 100)}% of original size · max ${Math.round(maxRatio * 100)}%)`;

  return { hasRatio: true, shrunk, pctText, pctColor, titleText };
}
