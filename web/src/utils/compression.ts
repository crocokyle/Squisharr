export const DEFAULT_MAX_RATIO = 0.98;
export const BEST_RATIO = 0.01; // 99% squished

type RGB = [number, number, number];

const GREEN_RGB: RGB = [52, 211, 153];  // emerald-400 (#34d399) at -100%
const YELLOW_RGB: RGB = [250, 204, 21]; // yellow-400 (#facc15) at 0%
const ORANGE_RGB: RGB = [251, 146, 60]; // orange-400 (#fb923c) above 0%
const RED_RGB: RGB = [248, 113, 113];   // red-400 (#f87171) at >= maxRatio

function lerpRGB(a: RGB, b: RGB, u: number): string {
  const t = Math.min(1, Math.max(0, u));
  const r = Math.round(a[0] + (b[0] - a[0]) * t);
  const g = Math.round(a[1] + (b[1] - a[1]) * t);
  const bl = Math.round(a[2] + (b[2] - a[2]) * t);
  return `rgb(${r}, ${g}, ${bl})`;
}

export function computeSquishHeatmapColor(ratio: number, maxRatio = DEFAULT_MAX_RATIO): string {
  // 0% to -100% (ratio <= 1.0): yellow -> green
  if (ratio <= 1.0) {
    return lerpRGB(YELLOW_RGB, GREEN_RGB, 1.0 - ratio);
  }
  // > 0% up to maxRatio (ratio > 1.0): orange -> red (clamps to red if maxRatio <= 1.0 or ratio >= maxRatio)
  if (maxRatio <= 1.0 || ratio >= maxRatio) {
    return lerpRGB(ORANGE_RGB, RED_RGB, 1);
  }
  return lerpRGB(ORANGE_RGB, RED_RGB, (ratio - 1.0) / (maxRatio - 1.0));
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
