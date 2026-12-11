import { useRef, useState } from 'react';
import { ChevronsLeftRight, Image as ImageIcon } from 'lucide-react';

interface Props {
  jobId: string;
  timestampSec?: number;
}

function formatTimestamp(sec?: number): string {
  if (sec === undefined || !Number.isFinite(sec) || sec < 0) return '';
  const total = Math.floor(sec);
  const hrs = Math.floor(total / 3600);
  const mins = Math.floor((total % 3600) / 60);
  const secs = total % 60;
  const mm = String(mins).padStart(2, '0');
  const ss = String(secs).padStart(2, '0');
  return hrs > 0 ? `${hrs}:${mm}:${ss}` : `${mm}:${ss}`;
}

export function BeforeAfterSlider({ jobId, timestampSec }: Props) {
  const containerRef = useRef<HTMLDivElement>(null);
  const [position, setPosition] = useState(50);
  const [dragging, setDragging] = useState(false);
  const [loadError, setLoadError] = useState(false);

  const updateFromClientX = (clientX: number) => {
    const el = containerRef.current;
    if (!el) return;
    const rect = el.getBoundingClientRect();
    if (rect.width <= 0) return;
    const pct = ((clientX - rect.left) / rect.width) * 100;
    setPosition(Math.max(0, Math.min(100, pct)));
  };

  const handlePointerDown = (e: React.PointerEvent<HTMLDivElement>) => {
    e.currentTarget.setPointerCapture(e.pointerId);
    setDragging(true);
    updateFromClientX(e.clientX);
  };

  const handlePointerMove = (e: React.PointerEvent<HTMLDivElement>) => {
    if (!dragging) return;
    updateFromClientX(e.clientX);
  };

  const handlePointerUp = (e: React.PointerEvent<HTMLDivElement>) => {
    if (!dragging) return;
    if (e.currentTarget.hasPointerCapture(e.pointerId)) {
      e.currentTarget.releasePointerCapture(e.pointerId);
    }
    setDragging(false);
  };

  const tsLabel = formatTimestamp(timestampSec);

  if (loadError) {
    return null;
  }

  return (
    <div className="mt-3 rounded-lg border border-neutral-800/80 bg-black p-2.5" data-testid="before-after-comparison">
      <div className="mb-2 flex items-center justify-between text-[11px] text-neutral-400">
        <span className="inline-flex items-center gap-1.5 font-medium text-neutral-200">
          <ImageIcon className="h-3.5 w-3.5 text-sky-400" />
          Quality Comparison
          {tsLabel && (
            <span className="rounded bg-neutral-900 px-1.5 py-0.5 font-mono text-[10px] text-neutral-400">
              @ {tsLabel}
            </span>
          )}
        </span>
        <span className="text-[10px] text-neutral-500">Drag slider to compare Before / After</span>
      </div>

      <div
        ref={containerRef}
        onPointerDown={handlePointerDown}
        onPointerMove={handlePointerMove}
        onPointerUp={handlePointerUp}
        onPointerCancel={handlePointerUp}
        role="slider"
        tabIndex={0}
        aria-label="Before and after frame comparison slider"
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuenow={Math.round(position)}
        onKeyDown={(e) => {
          if (e.key === 'ArrowLeft') setPosition((p) => Math.max(0, p - 2));
          if (e.key === 'ArrowRight') setPosition((p) => Math.min(100, p + 2));
        }}
        data-testid="before-after-slider"
        className="relative cursor-ew-resize select-none overflow-hidden rounded-md border border-neutral-800 bg-neutral-950 touch-none"
      >
        <img
          src={`/api/jobs/${jobId}/preview/after`}
          alt="After transcode"
          draggable={false}
          onError={() => setLoadError(true)}
          className="block h-auto w-full select-none pointer-events-none"
        />
        <img
          src={`/api/jobs/${jobId}/preview/before`}
          alt="Before transcode"
          draggable={false}
          onError={() => setLoadError(true)}
          style={{ clipPath: `inset(0 ${100 - position}% 0 0)` }}
          className="pointer-events-none absolute inset-0 h-full w-full select-none object-cover"
        />

        <div
          className="pointer-events-none absolute inset-y-0 w-0.5 bg-white/90 shadow-[0_0_6px_rgba(0,0,0,0.9)]"
          style={{ left: `${position}%` }}
        >
          <div className="absolute top-1/2 left-1/2 flex h-7 w-7 -translate-x-1/2 -translate-y-1/2 items-center justify-center rounded-full border border-white/80 bg-black/85 text-white shadow-lg">
            <ChevronsLeftRight className="h-3.5 w-3.5" />
          </div>
        </div>

        <span className="pointer-events-none absolute top-2 left-2 rounded bg-black/75 px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-neutral-200 backdrop-blur-xs">
          Before
        </span>
        <span className="pointer-events-none absolute top-2 right-2 rounded bg-emerald-950/80 px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-emerald-300 backdrop-blur-xs">
          After
        </span>
      </div>
    </div>
  );
}
