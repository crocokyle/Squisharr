import { useEffect, useState } from 'react';
import { api } from '../api';

const DEFAULT_MAX_RATIO = 0.98;
const BEST_RATIO = 0.01; // 99% squished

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

let cachedMaxRatios: Record<number, number> = {};
let cachedAt = 0;
let inFlightMaxRatios: Promise<Record<number, number>> | null = null;

export function useMaxRatioByLibrary(): Record<number, number> {
  const [map, setMap] = useState<Record<number, number>>(cachedMaxRatios);

  useEffect(() => {
    const now = Date.now();
    if (now - cachedAt < 30_000 && Object.keys(cachedMaxRatios).length > 0) {
      setMap(cachedMaxRatios);
      return;
    }
    if (!inFlightMaxRatios) {
      inFlightMaxRatios = Promise.all([api.listLibraries(), api.listProfiles()])
        .then(([libs, profs]) => {
          const profMax: Record<number, number> = {};
          for (const p of profs) {
            try {
              const cfg = JSON.parse(p.config_json || '{}');
              const mr = cfg?.guardrail?.max_size_ratio;
              if (typeof mr === 'number' && mr > 0) {
                profMax[p.id] = mr;
              }
            } catch {
              // ignore malformed profile JSON
            }
          }
          const next: Record<number, number> = {};
          for (const l of libs) {
            next[l.id] = profMax[l.profile_id] ?? DEFAULT_MAX_RATIO;
          }
          cachedMaxRatios = next;
          cachedAt = Date.now();
          return next;
        })
        .catch(() => cachedMaxRatios)
        .finally(() => {
          inFlightMaxRatios = null;
        });
    }
    let cancelled = false;
    inFlightMaxRatios.then((res) => {
      if (!cancelled) setMap(res);
    });
    return () => {
      cancelled = true;
    };
  }, []);

  return map;
}

export function ViseCompressionBadge({
  ratio,
  maxRatio = DEFAULT_MAX_RATIO,
  pill = true,
}: {
  ratio?: number;
  maxRatio?: number;
  pill?: boolean;
}) {
  const hasRatio = typeof ratio === 'number' && ratio > 0;
  const shrunk = hasRatio && ratio <= 1;
  const squishedPct = hasRatio ? Math.round((1 - ratio) * 100) : 0;
  const grewPct = hasRatio ? Math.round((ratio - 1) * 100) : 0;
  const pctText = !hasRatio ? '…' : shrunk ? (squishedPct > 0 ? `-${squishedPct}%` : '0%') : `+${grewPct}%`;
  const pctColor = hasRatio ? computeSquishHeatmapColor(ratio, maxRatio) : undefined;
  const titleText = !hasRatio
    ? 'Measuring live space saved'
    : shrunk
      ? `Live space saved: ${squishedPct}% squished (${Math.round(ratio * 100)}% of original size · max ${Math.round(maxRatio * 100)}%)`
      : `Live size increase: +${grewPct}% larger (${Math.round(ratio * 100)}% of original size · max ${Math.round(maxRatio * 100)}%)`;

  return (
    <span
      className={
        pill
          ? 'inline-flex shrink-0 items-center gap-1 rounded bg-black/55 px-1.5 py-0.5 text-[11px] ring-1 ring-white/10'
          : 'inline-flex shrink-0 items-center gap-1.5'
      }
      title={titleText}
    >
      <svg viewBox="0 0 36 26" className={pill ? 'h-4 w-5 shrink-0' : 'h-5 w-6 shrink-0'} aria-hidden="true">
        <style>{`
          @keyframes squisharrViseLeft {
            0%, 100% { transform: translateX(0px); }
            50% { transform: translateX(4.2px); }
          }
          @keyframes squisharrViseRight {
            0%, 100% { transform: translateX(0px); }
            50% { transform: translateX(-4.2px); }
          }
          @keyframes squisharrViseFile {
            0%, 100% { transform: scaleX(1) scaleY(1); }
            50% { transform: scaleX(0.24) scaleY(1.22); }
          }
          .vise-jaw-left { animation: squisharrViseLeft 1.6s ease-in-out infinite; }
          .vise-jaw-right { animation: squisharrViseRight 1.6s ease-in-out infinite; }
          .vise-file { transform-origin: 18px 9px; animation: squisharrViseFile 1.6s ease-in-out infinite; }
        `}</style>
        {/* Vise base & threaded screw */}
        <rect x="4" y="20" width="9" height="3" rx="1" fill="#3b82f6" />
        <rect x="5" y="18" width="7" height="2" rx="0.5" fill="#94a3b8" />
        <rect x="7" y="16" width="21" height="2.6" rx="1" fill="#94a3b8" />
        <line x1="11" y1="16" x2="10" y2="18.6" stroke="#475569" strokeWidth="1" />
        <line x1="15" y1="16" x2="14" y2="18.6" stroke="#475569" strokeWidth="1" />
        <line x1="19" y1="16" x2="18" y2="18.6" stroke="#475569" strokeWidth="1" />
        <line x1="23" y1="16" x2="22" y2="18.6" stroke="#475569" strokeWidth="1" />
        {/* Screw handle */}
        <rect x="29.5" y="12" width="2" height="10" rx="1" fill="#cbd5e1" />

        {/* Left & right vise jaws */}
        <g className="vise-jaw-left">
          <path d="M7 8h4v10H6.5C5.5 14 5.5 11 7 8z" fill="#3b82f6" />
          <rect x="10.5" y="6.5" width="2" height="7" rx="0.6" fill="#94a3b8" />
        </g>
        <g className="vise-jaw-right">
          <path d="M25 8h4c1.5 3 1.5 6 0.5 10H25V8z" fill="#3b82f6" />
          <rect x="23.5" y="6.5" width="2" height="7" rx="0.6" fill="#94a3b8" />
        </g>

        {/* Squeezed filmstrip file */}
        <g className="vise-file">
          <path
            d="M12.5 3.5C16 4.6 20 4.6 23.5 3.5V14.5C20 13.4 16 13.4 12.5 14.5Z"
            fill="#bae6fd"
            stroke="#1e3a5f"
            strokeWidth="1"
          />
          <rect x="14" y="4.8" width="1.3" height="1.3" fill="#1e3a5f" />
          <rect x="17.3" y="5.1" width="1.3" height="1.3" fill="#1e3a5f" />
          <rect x="20.7" y="4.8" width="1.3" height="1.3" fill="#1e3a5f" />
          <rect x="14" y="11.8" width="1.3" height="1.3" fill="#1e3a5f" />
          <rect x="17.3" y="11.5" width="1.3" height="1.3" fill="#1e3a5f" />
          <rect x="20.7" y="11.8" width="1.3" height="1.3" fill="#1e3a5f" />
          <path d="M15.2 7.8l1.6 1-1.6 1" fill="none" stroke="#1e3a5f" strokeWidth="1" strokeLinecap="round" strokeLinejoin="round" />
          <path d="M20.8 7.8l-1.6 1 1.6 1" fill="none" stroke="#1e3a5f" strokeWidth="1" strokeLinecap="round" strokeLinejoin="round" />
        </g>
      </svg>
      <span
        className={`font-mono font-semibold ${hasRatio ? '' : 'text-neutral-300'}`}
        style={pctColor ? { color: pctColor } : undefined}
      >
        {pctText}
      </span>
    </span>
  );
}
