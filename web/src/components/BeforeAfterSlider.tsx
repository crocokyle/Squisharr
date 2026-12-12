import { useEffect, useRef, useState } from 'react';
import { ChevronsLeftRight, Image as ImageIcon, Maximize2, X } from 'lucide-react';

interface Props {
  jobId: string;
  timestampSec?: number;
  verificationJson?: string;
}

function formatResolutionLabel(width?: number, height?: number): string {
  const w = width ?? 0;
  const h = height ?? 0;
  if (w <= 0 && h <= 0) return '';
  if (w >= 3800 || h >= 2100) return '4K';
  if (w >= 2500 || h >= 1400) return '1440p';
  if (w >= 1900 || h >= 1000) return '1080p';
  if (w >= 1260 || h >= 700) return '720p';
  if (h >= 480) return '480p';
  return h > 0 ? `${h}p` : `${w}w`;
}

function parseResolutionChange(verificationJson?: string): string {
  if (!verificationJson) return '';
  try {
    const v = JSON.parse(verificationJson) as {
      original_width?: number;
      original_height?: number;
      output_width?: number;
      output_height?: number;
    };
    const before = formatResolutionLabel(v.original_width, v.original_height);
    const after = formatResolutionLabel(v.output_width, v.output_height);
    if (before && after) return `${before} > ${after}`;
  } catch {
    // ignore malformed verification JSON
  }
  return '';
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

export function BeforeAfterSlider({ jobId, timestampSec, verificationJson }: Props) {
  const inlineRef = useRef<HTMLDivElement>(null);
  const modalRef = useRef<HTMLDivElement>(null);
  const [position, setPosition] = useState(50);
  const [dragging, setDragging] = useState(false);
  const [loadError, setLoadError] = useState(false);
  const [isFullscreen, setIsFullscreen] = useState(false);

  useEffect(() => {
    if (!isFullscreen) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.stopPropagation();
        setIsFullscreen(false);
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [isFullscreen]);

  const updateFromClientX = (clientX: number, fullscreen: boolean) => {
    const el = fullscreen ? modalRef.current : inlineRef.current;
    if (!el) return;
    const rect = el.getBoundingClientRect();
    if (rect.width <= 0) return;
    const pct = ((clientX - rect.left) / rect.width) * 100;
    setPosition(Math.max(0, Math.min(100, pct)));
  };

  const handlePointerDown = (fullscreen: boolean) => (e: React.PointerEvent<HTMLDivElement>) => {
    e.currentTarget.setPointerCapture(e.pointerId);
    setDragging(true);
    updateFromClientX(e.clientX, fullscreen);
  };

  const handlePointerMove = (fullscreen: boolean) => (e: React.PointerEvent<HTMLDivElement>) => {
    if (!dragging) return;
    updateFromClientX(e.clientX, fullscreen);
  };

  const handlePointerUp = (e: React.PointerEvent<HTMLDivElement>) => {
    if (!dragging) return;
    if (e.currentTarget.hasPointerCapture(e.pointerId)) {
      e.currentTarget.releasePointerCapture(e.pointerId);
    }
    setDragging(false);
  };

  const tsLabel = formatTimestamp(timestampSec);
  const resLabel = parseResolutionChange(verificationJson);

  if (loadError) {
    return null;
  }

  const renderSlider = (fullscreen: boolean) => (
    <div
      ref={fullscreen ? modalRef : inlineRef}
      onPointerDown={handlePointerDown(fullscreen)}
      onPointerMove={handlePointerMove(fullscreen)}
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
      data-testid={fullscreen ? 'before-after-slider-fullscreen' : 'before-after-slider'}
      className={
        fullscreen
          ? 'relative max-h-[calc(100vh-6rem)] max-w-full cursor-ew-resize select-none overflow-hidden rounded-lg border border-neutral-800 bg-neutral-950 touch-none'
          : 'relative cursor-ew-resize select-none overflow-hidden rounded-md border border-neutral-800 bg-neutral-950 touch-none'
      }
    >
      <img
        src={`/api/jobs/${jobId}/preview/after`}
        alt="After transcode"
        draggable={false}
        onError={() => setLoadError(true)}
        className={
          fullscreen
            ? 'pointer-events-none block max-h-[calc(100vh-6rem)] w-auto max-w-full select-none'
            : 'pointer-events-none block h-auto w-full select-none'
        }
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
      <span className="pointer-events-none absolute top-2 right-2 rounded bg-black/75 px-2 py-0.5 text-[10px] font-semibold uppercase tracking-wide text-neutral-200 backdrop-blur-xs">
        After
      </span>
    </div>
  );

  return (
    <>
      <div className="mt-3 rounded-lg border border-neutral-800/80 bg-black p-2.5" data-testid="before-after-comparison">
        <div className="mb-2 flex items-center justify-between gap-2 text-[11px] text-neutral-400">
          <span className="inline-flex items-center gap-1.5 font-medium text-neutral-200">
            <ImageIcon className="h-3.5 w-3.5 text-sky-400" />
            Quality Comparison
            {tsLabel && (
              <span className="rounded bg-neutral-900 px-1.5 py-0.5 font-mono text-[10px] text-neutral-400">
                @ {tsLabel}
              </span>
            )}
          </span>
          {resLabel && (
            <span
              data-testid="before-after-resolution"
              className="rounded bg-neutral-900 px-2 py-0.5 font-mono text-[10px] text-neutral-300"
            >
              {resLabel}
            </span>
          )}
          <div className="flex items-center gap-2">
            <span className="text-[10px] text-neutral-500">Drag slider to compare Before / After</span>
            <button
              type="button"
              onClick={() => setIsFullscreen(true)}
              aria-label="Open fullscreen comparison"
              title="Fullscreen"
              className="inline-flex items-center justify-center rounded border border-neutral-800 bg-neutral-950 p-1 text-neutral-300 hover:bg-neutral-800 hover:text-white"
            >
              <Maximize2 className="h-3 w-3" />
            </button>
          </div>
        </div>

        {renderSlider(false)}
      </div>

      {isFullscreen && (
        <div
          onClick={() => setIsFullscreen(false)}
          role="dialog"
          aria-modal="true"
          aria-label="Fullscreen frame quality comparison"
          className="fixed inset-0 z-[60] flex flex-col bg-black/95 p-4 backdrop-blur-sm sm:p-6"
        >
          <div
            onClick={(e) => e.stopPropagation()}
            className="mb-3 flex items-center justify-between gap-3 text-xs text-neutral-300"
          >
            <div className="flex items-center gap-2">
              <ImageIcon className="h-4 w-4 text-sky-400" />
              <span className="font-semibold text-white">Quality Comparison</span>
              {tsLabel && (
                <span className="rounded bg-neutral-900 px-2 py-0.5 font-mono text-[11px] text-neutral-400">
                  @ {tsLabel}
                </span>
              )}
              {resLabel && (
                <span className="rounded bg-neutral-900 px-2 py-0.5 font-mono text-[11px] text-neutral-300">
                  {resLabel}
                </span>
              )}
              <span className="hidden text-neutral-500 sm:inline">Drag slider to compare Before / After</span>
            </div>
            <button
              type="button"
              onClick={() => setIsFullscreen(false)}
              aria-label="Close fullscreen comparison"
              title="Close (Esc)"
              className="rounded-lg border border-neutral-800 bg-neutral-900 p-1.5 text-neutral-300 hover:bg-neutral-800 hover:text-white"
            >
              <X className="h-4 w-4" />
            </button>
          </div>

          <div
            onClick={(e) => {
              if (e.target === e.currentTarget) {
                setIsFullscreen(false);
              } else {
                e.stopPropagation();
              }
            }}
            className="flex min-h-0 flex-1 items-center justify-center"
          >
            {renderSlider(true)}
          </div>
        </div>
      )}
    </>
  );
}
