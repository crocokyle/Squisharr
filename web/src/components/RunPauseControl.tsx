import { Pause, Play } from 'lucide-react';

interface Props {
  paused: boolean;
  onSetPaused: (paused: boolean) => void;
}

export function RunPauseControl({ paused, onSetPaused }: Props) {
  return (
    <div className="inline-flex rounded-xl border border-neutral-800 bg-neutral-950 p-1 shadow-lg">
      <button
        onClick={() => onSetPaused(false)}
        className={`inline-flex items-center gap-2 rounded-lg px-4 py-2 text-sm font-semibold transition-all ${
          !paused
            ? 'animate-pulse bg-emerald-500 text-black'
            : 'text-neutral-400 hover:bg-neutral-900 hover:text-neutral-200'
        }`}
      >
        <Play className="h-4 w-4 fill-current" /> Run
      </button>
      <button
        onClick={() => onSetPaused(true)}
        className={`inline-flex items-center gap-2 rounded-lg px-4 py-2 text-sm font-semibold transition-all ${
          paused
            ? 'bg-amber-500 text-black'
            : 'text-neutral-400 hover:bg-neutral-900 hover:text-neutral-200'
        }`}
      >
        <Pause className="h-4 w-4 fill-current" /> Pause
      </button>
    </div>
  );
}
