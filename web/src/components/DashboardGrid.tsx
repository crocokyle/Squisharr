import { ReactNode, useEffect, useRef, useState } from 'react';
import { GripVertical, RotateCcw, Check } from 'lucide-react';

export interface DashboardWidgetDef {
  id: string;
  label: string;
  defaultColSpan: number;
  node: ReactNode;
}

export interface WidgetLayoutItem {
  id: string;
  colSpan: number; // 3, 4, 6, 8, 9, 12
  height?: number;
}

const STORAGE_KEY = 'squisharr_dashboard_layout_v1';
const ALLOWED_SPANS = [3, 4, 6, 8, 9, 12] as const;

function snapSpan(rawCols: number): number {
  let best: number = ALLOWED_SPANS[0];
  let bestDist = Math.abs(rawCols - best);
  for (const s of ALLOWED_SPANS) {
    const d = Math.abs(rawCols - s);
    if (d < bestDist) {
      bestDist = d;
      best = s;
    }
  }
  return best;
}

function colSpanClass(span: number): string {
  switch (span) {
    case 3:
      return 'lg:col-span-3';
    case 4:
      return 'lg:col-span-4';
    case 6:
      return 'lg:col-span-6';
    case 8:
      return 'lg:col-span-8';
    case 9:
      return 'lg:col-span-9';
    default:
      return 'lg:col-span-12';
  }
}

function loadLayout(): WidgetLayoutItem[] {
  try {
    const raw = localStorage.getItem(STORAGE_KEY);
    if (!raw) return [];
    const parsed = JSON.parse(raw);
    if (Array.isArray(parsed)) return parsed as WidgetLayoutItem[];
  } catch {
    // ignore storage errors
  }
  return [];
}

export function DashboardGrid({
  widgets,
  editMode,
  onDoneEdit,
}: {
  widgets: DashboardWidgetDef[];
  editMode: boolean;
  onDoneEdit?: () => void;
}) {
  const [savedLayout, setSavedLayout] = useState<WidgetLayoutItem[]>(loadLayout);
  const [draggingId, setDraggingId] = useState<string | null>(null);
  const [dragOverId, setDragOverId] = useState<string | null>(null);
  const [resizingId, setResizingId] = useState<string | null>(null);
  const gridRef = useRef<HTMLDivElement | null>(null);
  const resizeRef = useRef<{
    id: string;
    startX: number;
    startY: number;
    origSpan: number;
    origHeight: number;
    gridWidth: number;
  } | null>(null);

  // Merge current widgets with saved layout order/sizes.
  const orderedLayout: WidgetLayoutItem[] = (() => {
    const byId = new Map(widgets.map((w) => [w.id, w]));
    const result: WidgetLayoutItem[] = [];
    const seen = new Set<string>();
    for (const item of savedLayout) {
      const def = byId.get(item.id);
      if (def) {
        result.push({
          id: item.id,
          colSpan: ALLOWED_SPANS.includes(item.colSpan as (typeof ALLOWED_SPANS)[number])
            ? item.colSpan
            : def.defaultColSpan,
          height: typeof item.height === 'number' && item.height >= 100 ? item.height : undefined,
        });
        seen.add(item.id);
      }
    }
    for (const def of widgets) {
      if (!seen.has(def.id)) {
        result.push({ id: def.id, colSpan: def.defaultColSpan });
      }
    }
    return result;
  })();

  const persist = (next: WidgetLayoutItem[]) => {
    setSavedLayout(next);
    try {
      localStorage.setItem(STORAGE_KEY, JSON.stringify(next));
    } catch {
      // ignore storage errors
    }
  };

  useEffect(() => {
    const onMove = (e: PointerEvent) => {
      const r = resizeRef.current;
      if (!r) return;
      const dx = e.clientX - r.startX;
      const dy = e.clientY - r.startY;
      const colWidth = Math.max(40, r.gridWidth / 12);
      const nextSpan = snapSpan(r.origSpan + dx / colWidth);
      const nextHeight = Math.max(110, Math.min(1100, Math.round(r.origHeight + dy)));
      setSavedLayout((prev) => {
        const base = prev.length > 0 ? [...prev] : orderedLayout.map((x) => ({ ...x }));
        const idx = base.findIndex((x) => x.id === r.id);
        if (idx >= 0) {
          base[idx] = { ...base[idx], colSpan: nextSpan, height: nextHeight };
        } else {
          base.push({ id: r.id, colSpan: nextSpan, height: nextHeight });
        }
        return base;
      });
    };
    const onUp = () => {
      if (!resizeRef.current) return;
      resizeRef.current = null;
      setResizingId(null);
      setSavedLayout((cur) => {
        try {
          localStorage.setItem(STORAGE_KEY, JSON.stringify(cur));
        } catch {
          // ignore
        }
        return cur;
      });
    };
    window.addEventListener('pointermove', onMove);
    window.addEventListener('pointerup', onUp);
    return () => {
      window.removeEventListener('pointermove', onMove);
      window.removeEventListener('pointerup', onUp);
    };
  }, [orderedLayout]);

  const moveWidget = (fromId: string, toId: string) => {
    if (fromId === toId) return;
    const next = [...orderedLayout];
    const fromIdx = next.findIndex((x) => x.id === fromId);
    const toIdx = next.findIndex((x) => x.id === toId);
    if (fromIdx < 0 || toIdx < 0) return;
    const [moved] = next.splice(fromIdx, 1);
    next.splice(toIdx, 0, moved);
    persist(next);
  };

  const resetLayout = () => {
    setSavedLayout([]);
    try {
      localStorage.removeItem(STORAGE_KEY);
    } catch {
      // ignore
    }
  };

  const widgetMap = new Map(widgets.map((w) => [w.id, w]));

  return (
    <div className="space-y-4">
      {editMode && (
        <div className="flex flex-wrap items-center justify-between gap-3 rounded-xl border border-sky-500/40 bg-sky-950/25 px-4 py-2.5 text-xs">
          <span className="text-sky-200">
            <strong>Edit Dashboard Layout:</strong> Drag cards to reorder, or drag any bottom-right corner to resize width &amp; height.
          </span>
          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={resetLayout}
              className="inline-flex items-center gap-1.5 rounded-lg border border-neutral-700 bg-neutral-900 px-2.5 py-1 font-medium text-neutral-200 hover:bg-neutral-800"
            >
              <RotateCcw className="h-3.5 w-3.5" />
              Reset Layout
            </button>
            {onDoneEdit && (
              <button
                type="button"
                onClick={onDoneEdit}
                className="inline-flex items-center gap-1.5 rounded-lg bg-sky-600 px-2.5 py-1 font-medium text-white hover:bg-sky-500"
              >
                <Check className="h-3.5 w-3.5" />
                Done
              </button>
            )}
          </div>
        </div>
      )}

      <div ref={gridRef} className="grid grid-cols-1 gap-4 lg:grid-cols-12">
        {orderedLayout.map((item) => {
          const def = widgetMap.get(item.id);
          if (!def) return null;
          const isOver = editMode && dragOverId === item.id && draggingId !== item.id;
          return (
            <div
              key={item.id}
              draggable={editMode}
              onDragStart={(e) => {
                if (!editMode) return;
                setDraggingId(item.id);
                e.dataTransfer.effectAllowed = 'move';
                e.dataTransfer.setData('text/plain', item.id);
              }}
              onDragOver={(e) => {
                if (!editMode || !draggingId) return;
                e.preventDefault();
                if (dragOverId !== item.id) setDragOverId(item.id);
              }}
              onDrop={(e) => {
                if (!editMode) return;
                e.preventDefault();
                const fromId = draggingId || e.dataTransfer.getData('text/plain');
                if (fromId) moveWidget(fromId, item.id);
                setDraggingId(null);
                setDragOverId(null);
              }}
              onDragEnd={() => {
                setDraggingId(null);
                setDragOverId(null);
              }}
              style={item.height ? { height: item.height } : undefined}
              className={`relative col-span-1 ${colSpanClass(item.colSpan)} ${
                item.height ? 'overflow-auto' : ''
              } ${
                editMode
                  ? `rounded-xl ring-1 transition-[box-shadow,background-color] ${
                      isOver
                        ? 'ring-2 ring-sky-400 bg-sky-500/5'
                        : resizingId === item.id
                          ? 'ring-2 ring-emerald-400'
                          : 'ring-sky-500/35 hover:ring-sky-400/70'
                    }`
                  : ''
              }`}
            >
              {editMode && (
                <div className="pointer-events-none absolute right-2 top-2 z-20 inline-flex items-center gap-1 rounded-md border border-sky-500/30 bg-black/80 px-1.5 py-0.5 font-mono text-[10px] text-sky-300 backdrop-blur">
                  <GripVertical className="h-3 w-3" />
                  <span>{item.colSpan}/12</span>
                </div>
              )}

              <div className="sq-dash-card h-full [&>*]:h-full">{def.node}</div>

              {editMode && (
                <div
                  onPointerDown={(e) => {
                    if (e.button !== 0) return;
                    e.preventDefault();
                    e.stopPropagation();
                    const cardEl = e.currentTarget.parentElement;
                    const gridW = gridRef.current?.clientWidth ?? 1200;
                    resizeRef.current = {
                      id: item.id,
                      startX: e.clientX,
                      startY: e.clientY,
                      origSpan: item.colSpan,
                      origHeight: item.height ?? cardEl?.offsetHeight ?? 200,
                      gridWidth: gridW,
                    };
                    setResizingId(item.id);
                  }}
                  title="Drag to resize card width & height"
                  className="absolute bottom-1 right-1 z-20 h-5 w-5 cursor-nwse-resize rounded p-0.5 text-sky-400 hover:bg-sky-500/20"
                >
                  <svg viewBox="0 0 12 12" className="h-full w-full" aria-hidden="true">
                    <path d="M10 3.5L3.5 10M10 7.5L7.5 10" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
                  </svg>
                </div>
              )}
            </div>
          );
        })}
      </div>
    </div>
  );
}
