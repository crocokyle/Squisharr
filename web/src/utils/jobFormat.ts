import { EnrichedJob } from '../api';

export interface TaskDiffItem {
  type: 'video_transcode' | 'audio_filter' | 'subtitle_filter' | 'container_remux' | 'subtitle_removal';
  source_codec?: string;
  target_codec?: string;
  target_height?: number;
  max_bitrate_kbps?: number;
  tonemap_sdr?: boolean;
  preserve_hdr10?: boolean;
  max_channels?: number;
  language_filtered?: boolean;
  target_format?: string;
  strip_all?: boolean;
}

export type SortKey =
  | 'file'
  | 'library'
  | 'codec'
  | 'resolution'
  | 'tasks'
  | 'fps'
  | 'progress'
  | 'eta'
  | 'status'
  | 'bottleneck'
  | 'original'
  | 'output'
  | 'ratio'
  | 'time';

export const SORT_KEY_TO_QUEUE_SORT: Partial<Record<SortKey, { asc: string; desc: string }>> = {
  file: { asc: 'filename_asc', desc: 'filename_desc' },
  codec: { asc: 'video_codec_asc', desc: 'video_codec_desc' },
  resolution: { asc: 'resolution_asc', desc: 'resolution_desc' },
  original: { asc: 'size_asc', desc: 'size_desc' },
};

export function isTimeSortedTab(tab: 'queue' | 'active' | 'success' | 'failures' | 'complete'): boolean {
  return tab === 'success' || tab === 'failures' || tab === 'complete';
}

export function queueSortToHeaderSort(qs?: string): { key: SortKey; dir: 'asc' | 'desc' } | null {
  switch (qs) {
    case 'filename_asc':
      return { key: 'file', dir: 'asc' };
    case 'filename_desc':
      return { key: 'file', dir: 'desc' };
    case 'video_codec_asc':
      return { key: 'codec', dir: 'asc' };
    case 'video_codec_desc':
      return { key: 'codec', dir: 'desc' };
    case 'resolution_asc':
      return { key: 'resolution', dir: 'asc' };
    case 'resolution_desc':
      return { key: 'resolution', dir: 'desc' };
    case 'size_asc':
      return { key: 'original', dir: 'asc' };
    case 'size_desc':
      return { key: 'original', dir: 'desc' };
    default:
      return null;
  }
}

export function getBackfillType(job: Pick<EnrichedJob, 'task_diff_json' | 'worker_type'>): 'cpu' | 'gpu' | null {
  let tasks: TaskDiffItem[] = [];
  try {
    const parsed = JSON.parse(job.task_diff_json || '[]');
    if (Array.isArray(parsed)) tasks = parsed;
  } catch {
    return null;
  }
  const hasVideo = tasks.some((t) => t.type === 'video_transcode');
  if (hasVideo && job.worker_type === 'cpu') return 'cpu';
  if (!hasVideo && job.worker_type === 'gpu') return 'gpu';
  return null;
}

export interface CriteriaBadge {
  label: string;
  title: string;
  tone: 'gpu' | 'cpu' | 'io';
}

export function getWorkerCriteriaBadges(job: Pick<EnrichedJob, 'task_diff_json'>): CriteriaBadge[] {
  const badges: CriteriaBadge[] = [];
  let tasks: TaskDiffItem[] = [];
  try {
    const parsed = JSON.parse(job.task_diff_json || '[]');
    if (Array.isArray(parsed)) tasks = parsed;
  } catch {
    return badges;
  }

  for (const t of tasks) {
    if (t.type === 'video_transcode') {
      const codecChanged = Boolean(
        t.target_codec && (!t.source_codec || t.target_codec.toLowerCase() !== t.source_codec.toLowerCase()),
      );
      if (codecChanged && t.target_codec) {
        badges.push({
          label: 'video codec',
          title: `Target Video: ${t.target_codec.toUpperCase()} (GPU video transcode)`,
          tone: 'gpu',
        });
      }
      if (t.target_height && t.target_height > 0) {
        badges.push({
          label: 'resolution',
          title: `Scale video to ${t.target_height}p (GPU video transcode)`,
          tone: 'gpu',
        });
      }
      if (t.max_bitrate_kbps && t.max_bitrate_kbps > 0) {
        badges.push({
          label: 'max bitrate',
          title: `Source bitrate exceeds ${t.max_bitrate_kbps.toLocaleString()} kbps cap (GPU video transcode)`,
          tone: 'gpu',
        });
      }
      if (t.tonemap_sdr) {
        badges.push({
          label: 'hdr → sdr',
          title: 'HDR/Dolby Vision tonemapping to SDR required',
          tone: 'gpu',
        });
      } else if (t.preserve_hdr10) {
        badges.push({
          label: 'hdr10',
          title: 'Preserving HDR10 metadata during video transcode',
          tone: 'gpu',
        });
      }
    } else if (t.type === 'audio_filter') {
      const codecReencode = t.target_codec && t.target_codec !== 'copy' && t.target_codec !== 'ignore';
      const chReencode = Boolean(t.max_channels && t.max_channels > 0);
      if (t.language_filtered || (!codecReencode && !chReencode)) {
        badges.push({
          label: 'audio language',
          title: 'Filtering audio tracks by language (I/O stream copy)',
          tone: 'io',
        });
      }
      if (codecReencode) {
        badges.push({
          label: 'audio codec',
          title: `Target Audio: ${t.target_codec!.toUpperCase()} (CPU task if no video transcode)`,
          tone: 'cpu',
        });
      }
      if (chReencode) {
        badges.push({
          label: 'audio channels',
          title: `Max ${t.max_channels}ch audio downmix`,
          tone: 'cpu',
        });
      }
    } else if (t.type === 'subtitle_filter') {
      if (t.strip_all) {
        badges.push({
          label: 'strip subtitles',
          title: 'Removing all subtitle tracks (I/O stream copy)',
          tone: 'io',
        });
      } else {
        badges.push({
          label: 'subtitle language',
          title: 'Filtering subtitle tracks by language (I/O stream copy)',
          tone: 'io',
        });
        if (t.target_format && t.target_format !== 'copy') {
          badges.push({
            label: 'subtitle format',
            title: `Subtitle Format: ${t.target_format.toUpperCase()}`,
            tone: 'io',
          });
        }
      }
    } else if (t.type === 'container_remux') {
      badges.push({
        label: 'container',
        title: `Target Container: ${(t.target_format || 'remux').toUpperCase()} (I/O stream copy)`,
        tone: 'io',
      });
    } else if (t.type === 'subtitle_removal') {
      badges.push({
        label: 'remove subs',
        title: 'PaddleOCR subtitle detection + STTN video inpainting (sidecar)',
        tone: 'gpu',
      });
    }
  }

  return badges;
}
