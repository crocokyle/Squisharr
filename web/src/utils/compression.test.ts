import { describe, expect, it } from 'vitest';
import { computeSquishHeatmapColor, formatSquishDisplay } from './compression';

describe('computeSquishHeatmapColor', () => {
  it('interpolates yellow to green from 0% (1.0) to -100% (0.0)', () => {
    expect(computeSquishHeatmapColor(0.0, 0.98)).toBe('rgb(52, 211, 153)');
    expect(computeSquishHeatmapColor(1.0, 0.98)).toBe('rgb(250, 204, 21)');
    expect(computeSquishHeatmapColor(0.5, 0.98)).toBe('rgb(151, 208, 87)');
  });

  it('interpolates orange to red from >0% to maxRatio and clamps to red at or above maxRatio', () => {
    expect(computeSquishHeatmapColor(1.001, 1.2)).not.toBe('rgb(248, 113, 113)');
    expect(computeSquishHeatmapColor(1.1, 1.2)).toBe('rgb(250, 129, 87)');
    expect(computeSquishHeatmapColor(1.2, 1.2)).toBe('rgb(248, 113, 113)');
    expect(computeSquishHeatmapColor(1.05, 0.98)).toBe('rgb(248, 113, 113)');
  });
});

describe('formatSquishDisplay', () => {
  it('formats missing or zero ratio as pending', () => {
    const res = formatSquishDisplay(undefined);
    expect(res.hasRatio).toBe(false);
    expect(res.pctText).toBe('…');
  });

  it('formats negative squish for smaller files and positive for larger files', () => {
    const smaller = formatSquishDisplay(0.25, 0.98);
    expect(smaller.pctText).toBe('-75%');
    expect(smaller.shrunk).toBe(true);
    expect(smaller.titleText).toContain('75% squished');

    const larger = formatSquishDisplay(1.12, 0.98);
    expect(larger.pctText).toBe('+12%');
    expect(larger.shrunk).toBe(false);
    expect(larger.pctColor).toBe('rgb(248, 113, 113)');
    expect(larger.titleText).toContain('+12% larger');
  });
});
