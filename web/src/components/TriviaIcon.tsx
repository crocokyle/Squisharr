export function TriviaIcon({ className = 'h-5 w-5' }: { className?: string }) {
  return (
    <svg
      xmlns="http://www.w3.org/2000/svg"
      viewBox="0 0 32 32"
      aria-hidden="true"
      className={className}
    >
      <style>{`
        @keyframes triviaClapTop {
          0%, 58%, 100% { transform: rotate(0deg); }
          18%, 38% { transform: rotate(-22deg); }
          48% { transform: rotate(3deg); }
        }
        @keyframes triviaQPop {
          0%, 42%, 100% { transform: scale(1); opacity: 0.92; }
          52% { transform: scale(1.22); opacity: 1; }
          68% { transform: scale(0.96); opacity: 1; }
        }
        @keyframes triviaSpark {
          0%, 45%, 80%, 100% { opacity: 0; transform: scale(0.5); }
          55% { opacity: 1; transform: scale(1.1); }
        }
        .tr-slate-top {
          transform-origin: 5px 12.5px;
          animation: triviaClapTop 2.8s cubic-bezier(0.34, 1.4, 0.64, 1) infinite;
        }
        .tr-qmark {
          transform-origin: 16px 20px;
          animation: triviaQPop 2.8s ease-in-out infinite;
        }
        .tr-spark {
          transform-origin: 26px 7px;
          animation: triviaSpark 2.8s ease-out infinite;
        }
      `}</style>

      {/* Clapperboard main body */}
      <rect x="4" y="12.5" width="24" height="15" rx="2.5" fill="#312e81" stroke="#a855f7" strokeWidth="1.4" />

      {/* Top hinged striped clapper */}
      <g className="tr-slate-top">
        <rect x="4" y="7.5" width="24" height="5" rx="1.4" fill="#6d28d9" stroke="#c084fc" strokeWidth="1.2" />
        <polygon points="8,7.5 11.5,7.5 9.5,12.5 6,12.5" fill="#f8fafc" opacity="0.9" />
        <polygon points="15,7.5 18.5,7.5 16.5,12.5 13,12.5" fill="#f8fafc" opacity="0.9" />
        <polygon points="22,7.5 25.5,7.5 23.5,12.5 20,12.5" fill="#f8fafc" opacity="0.9" />
        <circle cx="5.8" cy="10" r="0.9" fill="#fbbf24" />
      </g>

      {/* Mystery '?' inside frame */}
      <g className="tr-qmark">
        <path
          d="M13.5 17.5a2.6 2.6 0 0 1 5.1.7c0 1.7-2.6 2.1-2.6 3.7"
          fill="none"
          stroke="#fbbf24"
          strokeWidth="2.1"
          strokeLinecap="round"
        />
        <circle cx="16" cy="24.5" r="1.2" fill="#fbbf24" />
      </g>

      {/* Sparkle on snap */}
      <path
        className="tr-spark"
        d="M26 4.5l.7 1.8 1.8.7-1.8.7-.7 1.8-.7-1.8-1.8-.7 1.8-.7z"
        fill="#fde047"
      />
    </svg>
  );
}
