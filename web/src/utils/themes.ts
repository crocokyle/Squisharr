export type ThemeId = 'oled' | 'midnight' | 'nord' | 'cinema' | 'forest' | 'paper' | 'daylight';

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
    name: 'Midnight Slate',
    mode: 'dark',
    description: 'Deep navy-slate surfaces with cool blue undertones',
    swatches: { bg: '#090d16', card: '#0f172a', border: '#1e293b', text: '#f1f5f9', accent: '#38bdf8' },
  },
  {
    id: 'nord',
    name: 'Nordic Frost',
    mode: 'dark',
    description: 'Soft arctic charcoal palette with muted icy borders',
    swatches: { bg: '#1b2029', card: '#232935', border: '#343d4e', text: '#eceff4', accent: '#88c0d0' },
  },
  {
    id: 'cinema',
    name: 'Velvet Cinema',
    mode: 'dark',
    description: 'Dark theater plum-black with subtle violet depth',
    swatches: { bg: '#0e0914', card: '#171021', border: '#2d1f3d', text: '#f5f3ff', accent: '#c084fc' },
  },
  {
    id: 'forest',
    name: 'Deep Forest',
    mode: 'dark',
    description: 'Rich pine-charcoal surfaces with emerald undertones',
    swatches: { bg: '#060f0b', card: '#0c1914', border: '#1a3329', text: '#ecfdf5', accent: '#34d399' },
  },
  {
    id: 'paper',
    name: 'Warm Paper',
    mode: 'light',
    description: 'Soft warm off-white canvas easy on the eyes in daylight',
    swatches: { bg: '#f4f2ec', card: '#ffffff', border: '#ddd8cc', text: '#1c1917', accent: '#0284c7' },
  },
  {
    id: 'daylight',
    name: 'Clean Daylight',
    mode: 'light',
    description: 'Crisp cool light theme with slate-tinted borders',
    swatches: { bg: '#f1f5f9', card: '#ffffff', border: '#cbd5e1', text: '#0f172a', accent: '#0284c7' },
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
