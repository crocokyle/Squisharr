export type ThemeId = 'oled' | 'midnight' | 'nord' | 'cinema' | 'forest' | 'ember' | 'lofi' | 'paper' | 'daylight';

export interface ThemeDef {
  id: ThemeId;
  name: string;
  mode: 'dark' | 'light';
  description: string;
  swatches: {
    bg: string;
    card: string;
    border: string;
    text: string;
    accent: string;
  };
}

export const THEMES: ThemeDef[] = [
  {
    id: 'oled',
    name: 'Obsidian (Default)',
    mode: 'dark',
    description: 'Pure OLED black canvas with high-contrast neutral cards',
    swatches: { bg: '#000000', card: '#0a0a0a', border: '#262626', text: '#ffffff', accent: '#38bdf8' },
  },
  {
    id: 'midnight',
    name: 'Slate Blue',
    mode: 'dark',
    description: 'Cool slate-navy surfaces with crisp high-contrast borders',
    swatches: { bg: '#0a0f1a', card: '#111827', border: '#26334a', text: '#f8fafc', accent: '#38bdf8' },
  },
  {
    id: 'nord',
    name: 'Nord',
    mode: 'dark',
    description: 'Muted arctic-grey surfaces tuned for long monitoring sessions',
    swatches: { bg: '#1c212b', card: '#242a37', border: '#3b4559', text: '#f3f6fa', accent: '#88c0d0' },
  },
  {
    id: 'cinema',
    name: 'Grading Suite',
    mode: 'dark',
    description: 'Warm charcoal-plum surfaces inspired by color-grading rooms',
    swatches: { bg: '#121014', card: '#1b171f', border: '#362e3f', text: '#faf8fc', accent: '#c084fc' },
  },
  {
    id: 'forest',
    name: 'Pine Slate',
    mode: 'dark',
    description: 'Deep evergreen-tinted charcoal with restrained borders',
    swatches: { bg: '#0a120f', card: '#101c17', border: '#253e33', text: '#f3faf6', accent: '#34d399' },
  },
  {
    id: 'ember',
    name: 'Ember',
    mode: 'dark',
    description: 'Warm graphite surfaces with crisp orange accents',
    swatches: { bg: '#110d0b', card: '#1a1411', border: '#3a2b24', text: '#faf6f3', accent: '#f97316' },
  },
  {
    id: 'lofi',
    name: 'Lofi 8-Bit',
    mode: 'dark',
    description: '8-bit sunset skyline, warm twilight oranges, magenta, and cat-eye mint',
    swatches: { bg: '#140f29', card: '#21173b', border: '#633e8c', text: '#fff6f0', accent: '#ff8c42' },
  },
  {
    id: 'paper',
    name: 'Warm Paper',
    mode: 'light',
    description: 'Warm stone canvas with white cards and ink-dark typography',
    swatches: { bg: '#e7e1d4', card: '#ffffff', border: '#bfb6a3', text: '#171412', accent: '#0369a1' },
  },
  {
    id: 'daylight',
    name: 'Daylight',
    mode: 'light',
    description: 'Cool slate-200 canvas with white cards and crisp borders',
    swatches: { bg: '#e2e8f0', card: '#ffffff', border: '#b4c2d4', text: '#0f172a', accent: '#0369a1' },
  },
];

const THEME_STORAGE_KEY = 'squisharr_ui_theme';

export function isValidThemeId(val: string | undefined | null): val is ThemeId {
  return THEMES.some((t) => t.id === val);
}

export function getInitialTheme(): ThemeId {
  try {
    const saved = localStorage.getItem(THEME_STORAGE_KEY);
    if (isValidThemeId(saved)) return saved;
  } catch {
    // ignore
  }
  return 'oled';
}

export function applyTheme(id: ThemeId) {
  if (typeof document !== 'undefined') {
    document.documentElement.dataset.theme = id;
  }
  try {
    localStorage.setItem(THEME_STORAGE_KEY, id);
  } catch {
    // ignore
  }
}
