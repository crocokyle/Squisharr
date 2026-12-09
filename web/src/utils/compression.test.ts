import { describe, expect, it } from 'vitest';
import { computeSquishHeatmapColor, formatSquishDisplay } from './compression';

describe('computeSquishHeatmapColor', () => {
  it('returns emerald green at or below 99% squished (ratio <= 0.01)', () => {
    expect(computeSquishHeatmapColor(0.01, 0.98)).toBe('rgb(52, 211, 153)');
    expect(computeSquishHeatmapColor(0.001, 0.98)).toBe('rgb(52, 211, 153)');
  });

  it('returns red at or above maxRatio', () => {
    expect(computeSquishHeatmapColor(0.98, 0.98)).toBe('rgb(248, 113, 113)');
    expect(computeSquishHeatmapColor(1.25, 0.98)).toBe('rgb(248, 113, 113)');
    expect(computeSquishHeatmapColor(0.85, 0.85)).toBe('rgb(248, 113, 113)');
  });

  it('interpolates through yellow and orange between best and maxRatio', () => {
    const mid = computeSquishHeatmapColor(0.45, 0.98);
    expect(mid).not.toBe('rgb(52, 211, 153)');
    expect(mid).not.toBe('rgb(248, 113, 113)');
    expect(mid).toMatch(/^rgb\(\d+, \d+, \d+\)$/);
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
