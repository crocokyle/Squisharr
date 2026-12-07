import { useEffect, useMemo, useState } from 'react';
import { ChevronRight, Folder, HardDrive, RefreshCw, X } from 'lucide-react';
import { api, formatBytes, Library, LibraryTreemapResponse, TreemapFileEntry } from '../api';

interface TreeItem {
  key: string;
  name: string;
  isFolder: boolean;
  sizeBytes: number;
  fileCount: number;
  codec: string;
  status?: string;
  width?: number;
  height?: number;
  fullPath: string;
}

interface LayoutRect {
  item: TreeItem;
  x: number;
  y: number;
  w: number;
  h: number;
}

const CODEC_COLORS: Record<string, { bg: string; label: string }> = {
  hevc: { bg: '#10b981', label: 'HEVC / H.265' },
  h265: { bg: '#10b981', label: 'HEVC / H.265' },
  av1: { bg: '#06b6d4', label: 'AV1' },
  h264: { bg: '#f59e0b', label: 'H.264' },
  avc: { bg: '#f59e0b', label: 'H.264' },
  mpeg2video: { bg: '#f43f5e', label: 'MPEG-2' },
  vc1: { bg: '#ec4899', label: 'VC-1' },
  vp9: { bg: '#8b5cf6', label: 'VP9' },
  folder: { bg: '#3b82f6', label: 'Folder' },
  unknown: { bg: '#64748b', label: 'Other / Unprobed' },
};

function codecColor(codec: string, isFolder: boolean): string {
  if (isFolder && (!codec || codec === 'mixed')) return CODEC_COLORS.folder.bg;
  const key = codec.toLowerCase();
  return CODEC_COLORS[key]?.bg ?? CODEC_COLORS.unknown.bg;
}

// Bruls-Huizing-van Wijk squarified treemap layout in normalized 100x100 percentage coordinates.
function squarify(items: TreeItem[], x = 0, y = 0, w = 100, h = 100): LayoutRect[] {
  const positive = items.filter((it) => it.sizeBytes > 0);
  if (positive.length === 0 || w <= 0 || h <= 0) return [];

  const total = positive.reduce((s, it) => s + it.sizeBytes, 0);
  if (total <= 0) return [];

  const sorted = [...positive].sort((a, b) => b.sizeBytes - a.sizeBytes);
  const totalArea = w * h;
  const areas = sorted.map((it) => (it.sizeBytes / total) * totalArea);

  const rects: LayoutRect[] = [];

  const worstRatio = (rowAreas: number[], sideLen: number): number => {
    if (rowAreas.length === 0 || sideLen <= 0) return Infinity;
    const sum = rowAreas.reduce((s, a) => s + a, 0);
    const maxA = Math.max(...rowAreas);
    const minA = Math.min(...rowAreas);
    const s2 = sideLen * sideLen;
    return Math.max((s2 * maxA) / (sum * sum), (sum * sum) / (s2 * minA));
  };

  let idx = 0;
  let rx = x;
  let ry = y;
  let rw = w;
  let rh = h;

  while (idx < sorted.length) {
    const horizontal = rw >= rh;
    const sideLen = horizontal ? rh : rw;
    const rowItems: TreeItem[] = [];
    const rowAreas: number[] = [];

    while (idx < sorted.length) {
      const nextArea = areas[idx];
      if (rowAreas.length === 0) {
        rowItems.push(sorted[idx]);
        rowAreas.push(nextArea);
        idx++;
        continue;
      }
      const curWorst = worstRatio(rowAreas, sideLen);
      const nextWorst = worstRatio([...rowAreas, nextArea], sideLen);
      if (nextWorst <= curWorst) {
        rowItems.push(sorted[idx]);
        rowAreas.push(nextArea);
        idx++;
      } else {
        break;
      }
    }

    const rowSum = rowAreas.reduce((s, a) => s + a, 0);
    const thickness = sideLen > 0 ? rowSum / sideLen : 0;
    let offset = 0;

    for (let i = 0; i < rowItems.length; i++) {
      const len = thickness > 0 ? rowAreas[i] / thickness : 0;
      if (horizontal) {
        rects.push({
          item: rowItems[i],
          x: rx,
          y: ry + offset,
          w: thickness,
          h: len,
        });
      } else {
        rects.push({
          item: rowItems[i],
          x: rx + offset,
          y: ry,
          w: len,
          h: thickness,
        });
      }
      offset += len;
    }

    if (horizontal) {
      rx += thickness;
      rw = Math.max(0, rw - thickness);
    } else {
      ry += thickness;
      rh = Math.max(0, rh - thickness);
    }
  }

  return rects;
}

export function LibraryTreemap({
  library,
  onClose,
}: {
  library: Library;
  onClose: () => void;
}) {
  const [data, setData] = useState<LibraryTreemapResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [prefix, setPrefix] = useState('');
  const [hovered, setHovered] = useState<TreeItem | null>(null);

  const load = () => {
    setLoading(true);
    setError('');
    api
      .libraryTreemap(library.id)
      .then((res) => {
        setData(res);
      })
      .catch((err) => {
        setError(err instanceof Error ? err.message : 'Failed to load library storage map');
      })
      .finally(() => setLoading(false));
  };

  useEffect(() => {
    setPrefix('');
    setHovered(null);
    load();
  }, [library.id]);

  // Build children at the current folder prefix (WinDirStat directory level + drill-down).
  const { items, currentTotalBytes, currentFileCount } = useMemo(() => {
    const files: TreemapFileEntry[] = data?.files ?? [];
    const folderMap = new Map<string, { size: number; count: number; codecBytes: Map<string, number> }>();
    const directFiles: TreeItem[] = [];
    let total = 0;
    let count = 0;

    for (const f of files) {
      if (prefix && !f.path.startsWith(prefix + '/')) continue;
      const rel = prefix ? f.path.slice(prefix.length + 1) : f.path;
      if (!rel) continue;
      total += f.size_bytes;
      count += 1;
      const slashIdx = rel.indexOf('/');
      if (slashIdx >= 0) {
        const dirName = rel.slice(0, slashIdx);
        let acc = folderMap.get(dirName);
        if (!acc) {
          acc = { size: 0, count: 0, codecBytes: new Map() };
          folderMap.set(dirName, acc);
        }
        acc.size += f.size_bytes;
        acc.count += 1;
        const c = f.codec || 'unknown';
        acc.codecBytes.set(c, (acc.codecBytes.get(c) ?? 0) + f.size_bytes);
      } else {
        directFiles.push({
          key: `file:${f.id}`,
          name: rel,
          isFolder: false,
          sizeBytes: f.size_bytes,
          fileCount: 1,
          codec: f.codec || 'unknown',
          status: f.status,
          width: f.width,
          height: f.height,
          fullPath: f.path,
        });
      }
    }

    const folderItems: TreeItem[] = [];
    for (const [dirName, acc] of folderMap.entries()) {
      let dominantCodec = 'mixed';
      let bestBytes = 0;
      for (const [c, b] of acc.codecBytes.entries()) {
        if (b > bestBytes) {
          bestBytes = b;
          dominantCodec = c;
        }
      }
      folderItems.push({
        key: `dir:${prefix ? `${prefix}/` : ''}${dirName}`,
        name: dirName,
        isFolder: true,
        sizeBytes: acc.size,
        fileCount: acc.count,
        codec: dominantCodec,
        fullPath: prefix ? `${prefix}/${dirName}` : dirName,
      });
    }

    const combined = [...folderItems, ...directFiles].sort((a, b) => b.sizeBytes - a.sizeBytes);
    // Cap treemap tile count to top 160 items + an aggregated "Other small items" tile so rendering stays instant.
    let displayItems = combined;
    if (combined.length > 160) {
      const head = combined.slice(0, 159);
      const tail = combined.slice(159);
      const tailBytes = tail.reduce((s, it) => s + it.sizeBytes, 0);
      const tailCount = tail.reduce((s, it) => s + it.fileCount, 0);
      displayItems = [
        ...head,
        {
          key: 'other-small',
          name: `${tail.length} smaller items`,
          isFolder: false,
          sizeBytes: tailBytes,
          fileCount: tailCount,
          codec: 'unknown',
          fullPath: `${tail.length} smaller items`,
        },
      ];
    }

    return { items: displayItems, currentTotalBytes: total, currentFileCount: count };
  }, [data, prefix]);

  const rects = useMemo(() => squarify(items), [items]);
  const breadcrumbs = prefix ? prefix.split('/') : [];

  const topCodecs = useMemo(() => {
    const entries = Object.entries(data?.codec_bytes ?? {}).sort((a, b) => b[1] - a[1]);
    return entries.slice(0, 6);
  }, [data]);

  return (
    <div className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-5 space-y-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div>
          <div className="flex items-center gap-2">
            <HardDrive className="h-4 w-4 text-sky-400" />
            <h3 className="text-base font-semibold text-white">Storage Map: {library.name}</h3>
          </div>
          <p className="mt-0.5 text-xs text-neutral-400">
            WinDirStat-style treemap sized by file bytes and colored by video codec. Click any folder block to drill down.
          </p>
        </div>
        <div className="flex items-center gap-2">
          <button
            type="button"
            onClick={load}
            disabled={loading}
            className="inline-flex items-center gap-1.5 rounded-lg border border-neutral-800 bg-black px-2.5 py-1.5 text-xs text-neutral-300 hover:bg-neutral-900 disabled:opacity-50"
          >
            <RefreshCw className={`h-3.5 w-3.5 ${loading ? 'animate-spin' : ''}`} />
            Refresh
          </button>
          <button
            type="button"
            onClick={onClose}
            aria-label="Close storage map"
            className="rounded-lg border border-neutral-800 bg-black p-1.5 text-neutral-400 hover:bg-neutral-900 hover:text-white"
          >
            <X className="h-4 w-4" />
          </button>
        </div>
      </div>

      {/* Summary & codec breakdown */}
      <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-neutral-800/80 bg-black/70 px-3.5 py-2.5 text-xs">
        <div className="flex flex-wrap items-center gap-1 text-neutral-300">
          <button
            type="button"
            onClick={() => setPrefix('')}
            className={`rounded px-1.5 py-0.5 font-medium ${
              prefix === '' ? 'bg-sky-500/20 text-sky-300' : 'text-neutral-400 hover:text-white'
            }`}
          >
            {library.name}
          </button>
          {breadcrumbs.map((seg, idx) => {
            const target = breadcrumbs.slice(0, idx + 1).join('/');
            const isLast = idx === breadcrumbs.length - 1;
            return (
              <span key={target} className="inline-flex items-center gap-1">
                <ChevronRight className="h-3.5 w-3.5 text-neutral-600" />
                <button
                  type="button"
                  onClick={() => setPrefix(target)}
                  className={`rounded px-1.5 py-0.5 font-medium ${
                    isLast ? 'bg-sky-500/20 text-sky-300' : 'text-neutral-400 hover:text-white'
                  }`}
                >
                  {seg}
                </button>
              </span>
            );
          })}
          <span className="ml-2 font-mono text-[11px] text-neutral-400">
            {formatBytes(currentTotalBytes)} · {currentFileCount} {currentFileCount === 1 ? 'file' : 'files'}
          </span>
        </div>

        <div className="flex flex-wrap items-center gap-3 text-[11px]">
          {topCodecs.map(([codec, bytes]) => (
            <span key={codec} className="inline-flex items-center gap-1.5 text-neutral-300">
              <span
                className="h-2.5 w-2.5 rounded-sm"
                style={{ backgroundColor: codecColor(codec, false) }}
              />
              <span className="uppercase">{codec}</span>
              <span className="font-mono text-neutral-500">{formatBytes(bytes)}</span>
            </span>
          ))}
        </div>
      </div>

      {error && (
        <div className="rounded-lg border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-xs text-rose-300">
          {error}
        </div>
      )}

      {loading ? (
        <div className="flex h-80 items-center justify-center rounded-lg border border-neutral-800/80 bg-black text-xs text-neutral-500">
          Loading storage map...
        </div>
      ) : rects.length === 0 ? (
        <div className="flex h-64 items-center justify-center rounded-lg border border-dashed border-neutral-800 text-xs text-neutral-500">
          No scanned media files in this location yet. Run a library scan first.
        </div>
      ) : (
        <div className="relative h-[380px] w-full overflow-hidden rounded-lg border border-neutral-800 bg-black">
          {rects.map(({ item, x, y, w, h }) => {
            const color = codecColor(item.codec, item.isFolder);
            const showLabel = w >= 7 && h >= 8;
            const showSize = w >= 10 && h >= 13;
            const pct = currentTotalBytes > 0 ? (item.sizeBytes / currentTotalBytes) * 100 : 0;
            return (
              <button
                key={item.key}
                type="button"
                onMouseEnter={() => setHovered(item)}
                onMouseLeave={() => setHovered((cur) => (cur?.key === item.key ? null : cur))}
                onClick={() => {
                  if (item.isFolder) setPrefix(item.fullPath);
                }}
                title={`${item.fullPath} — ${formatBytes(item.sizeBytes)} (${pct.toFixed(1)}%) · ${item.codec.toUpperCase()}`}
                style={{
                  left: `${x}%`,
                  top: `${y}%`,
                  width: `${w}%`,
                  height: `${h}%`,
                  background: `radial-gradient(circle at 30% 25%, ${color}dd, ${color}88 70%, ${color}55)`,
                }}
                className={`absolute overflow-hidden border border-black/80 p-1 text-left transition-opacity hover:brightness-125 ${
                  item.isFolder ? 'cursor-pointer' : 'cursor-default'
                }`}
              >
                {showLabel && (
                  <div className="flex items-center gap-1 truncate text-[11px] font-semibold text-white drop-shadow">
                    {item.isFolder && <Folder className="h-3 w-3 shrink-0 text-white/90" />}
                    <span className="truncate">{item.name}</span>
                  </div>
                )}
                {showSize && (
                  <div className="truncate font-mono text-[10px] text-white/90 drop-shadow">
                    {formatBytes(item.sizeBytes)}
                  </div>
                )}
              </button>
            );
          })}
        </div>
      )}

      {/* Hover details bar */}
      <div className="flex min-h-[2rem] flex-wrap items-center justify-between gap-2 rounded-lg border border-neutral-800/80 bg-black/60 px-3 py-1.5 text-xs">
        {hovered ? (
          <>
            <span className="flex min-w-0 items-center gap-1.5 font-medium text-neutral-100">
              {hovered.isFolder && <Folder className="h-3.5 w-3.5 shrink-0 text-sky-400" />}
              <span className="truncate">{hovered.fullPath}</span>
            </span>
            <span className="flex shrink-0 items-center gap-3 font-mono text-[11px] text-neutral-300">
              <span>{formatBytes(hovered.sizeBytes)}</span>
              {hovered.isFolder && <span>{hovered.fileCount} files</span>}
              <span className="uppercase text-sky-300">{hovered.codec}</span>
              {hovered.width && hovered.height ? <span>{hovered.width}x{hovered.height}</span> : null}
              {hovered.status ? <span className="text-neutral-400">{hovered.status}</span> : null}
            </span>
          </>
        ) : (
          <span className="text-neutral-500">Hover over any block to inspect file size, codec, and resolution.</span>
        )}
      </div>
    </div>
  );
}
