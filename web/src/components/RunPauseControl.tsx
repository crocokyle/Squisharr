import { Pause, Play } from 'lucide-react';

interface Props {
  paused: boolean;
  onSetPaused: (paused: boolean) => void;
  compact?: boolean;
}

export function RunPauseControl({ paused, onSetPaused, compact = false }: Props) {
  const pad = compact ? 'p-1.5' : 'p-2';
  const iconCls = compact ? 'h-3.5 w-3.5 fill-current' : 'h-4 w-4 fill-current';
  return (
    <div className="inline-flex rounded-xl border border-neutral-800 bg-neutral-950 p-1 shadow-lg">
      <button
        onClick={() => onSetPaused(false)}
        title="Run"
        aria-label="Run"
        className={`inline-flex items-center justify-center rounded-lg font-semibold transition-all ${pad} ${
          !paused
            ? 'animate-pulse bg-emerald-500 text-black'
            : 'text-neutral-400 hover:bg-neutral-900 hover:text-neutral-200'
        }`}
      >
        <Play className={iconCls} />
      </button>
      <button
        onClick={() => onSetPaused(true)}
        title="Pause"
        aria-label="Pause"
        className={`inline-flex items-center justify-center rounded-lg font-semibold transition-all ${pad} ${
          paused
            ? 'bg-amber-500 text-black'
            : 'text-neutral-400 hover:bg-neutral-900 hover:text-neutral-200'
        }`}
      >
        <Pause className={iconCls} />
      </button>
    </div>
  );
}
