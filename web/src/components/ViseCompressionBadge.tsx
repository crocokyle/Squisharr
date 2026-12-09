export function ViseCompressionBadge({ ratio, pill = true }: { ratio?: number; pill?: boolean }) {
  const hasRatio = typeof ratio === 'number' && ratio > 0;
  const shrunk = hasRatio && ratio <= 1;
  const squishedPct = hasRatio ? Math.round((1 - ratio) * 100) : 0;
  const grewPct = hasRatio ? Math.round((ratio - 1) * 100) : 0;
  const pctText = !hasRatio ? '…' : shrunk ? (squishedPct > 0 ? `-${squishedPct}%` : '0%') : `+${grewPct}%`;
  const ratioColor = !hasRatio
    ? 'text-neutral-300'
    : shrunk
      ? 'text-emerald-400'
      : 'text-amber-400';
  const titleText = !hasRatio
    ? 'Measuring live space saved'
    : shrunk
      ? `Live space saved: ${squishedPct}% squished (${Math.round(ratio * 100)}% of original size)`
      : `Live size increase: +${grewPct}% larger (${Math.round(ratio * 100)}% of original size)`;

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
      <span className={`font-mono font-semibold ${ratioColor}`}>{pctText}</span>
    </span>
  );
}
