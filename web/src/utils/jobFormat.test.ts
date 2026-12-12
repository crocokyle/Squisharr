import { describe, expect, it } from 'vitest';
import { getBackfillType, getWorkerCriteriaBadges, isTimeSortedTab, queueSortToHeaderSort } from './jobFormat';

describe('jobFormat utilities', () => {
  it('identifies time-sorted tabs', () => {
    expect(isTimeSortedTab('success')).toBe(true);
    expect(isTimeSortedTab('failures')).toBe(true);
    expect(isTimeSortedTab('complete')).toBe(true);
    expect(isTimeSortedTab('queue')).toBe(false);
    expect(isTimeSortedTab('active')).toBe(false);
  });

  it('maps queueSort query strings to header sort state', () => {
    expect(queueSortToHeaderSort('size_desc')).toEqual({ key: 'original', dir: 'desc' });
    expect(queueSortToHeaderSort('filename_asc')).toEqual({ key: 'file', dir: 'asc' });
    expect(queueSortToHeaderSort('unknown')).toBeNull();
  });

  it('detects CPU/GPU overflow backfill', () => {
    expect(getBackfillType({ task_diff_json: JSON.stringify([{ type: 'video_transcode' }]), worker_type: 'cpu' })).toBe('cpu');
    expect(getBackfillType({ task_diff_json: JSON.stringify([{ type: 'audio_filter' }]), worker_type: 'gpu' })).toBe('gpu');
    expect(getBackfillType({ task_diff_json: JSON.stringify([{ type: 'video_transcode' }]), worker_type: 'gpu' })).toBeNull();
  });

  it('builds worker criteria badges from task_diff_json', () => {
    const badges = getWorkerCriteriaBadges({
      task_diff_json: JSON.stringify([
        { type: 'video_transcode', target_codec: 'hevc', target_height: 1080, preserve_hdr10: true },
        { type: 'audio_filter', target_codec: 'aac' },
        { type: 'subtitle_filter', strip_all: true },
      ]),
    });
    expect(badges.map((b) => b.label)).toEqual(['video codec', 'resolution', 'hdr10', 'audio codec', 'strip subtitles']);
    expect(badges[0].tone).toBe('gpu');
    expect(badges[3].tone).toBe('cpu');
    expect(badges[4].tone).toBe('io');
  });

  it('omits video codec when source_codec matches target_codec and shows max bitrate & combined audio language', () => {
    const badges = getWorkerCriteriaBadges({
      task_diff_json: JSON.stringify([
        { type: 'video_transcode', source_codec: 'hevc', target_codec: 'hevc', max_bitrate_kbps: 18000 },
        { type: 'audio_filter', target_codec: 'aac', language_filtered: true },
      ]),
    });
    expect(badges.map((b) => b.label)).toEqual(['max bitrate', 'audio language', 'audio codec']);
    expect(badges[0].tone).toBe('gpu');
    expect(badges[1].tone).toBe('io');
    expect(badges[2].tone).toBe('cpu');
  });
});
