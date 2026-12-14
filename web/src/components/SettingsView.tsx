import { Code2, Download, Eraser, FileText, FolderOpen, Palette, Server, Sliders } from 'lucide-react';
import { AppearanceView } from './AppearanceView';
import { SetupWizard } from './SetupWizard';
import { DownloadsView } from './DownloadsView';
import { DeveloperView } from './DeveloperView';
import { LoggingView } from './LoggingView';
import { SubtitleRemovalView } from './SubtitleRemovalView';

export type SettingsSection = 'profiles' | 'libraries' | 'nodes' | 'downloads' | 'subtitle-removal' | 'logging' | 'appearance' | 'developer';

const SETTINGS_NAV: { id: SettingsSection; label: string; icon: typeof Sliders }[] = [
  { id: 'profiles', label: 'Profiles', icon: Sliders },
  { id: 'libraries', label: 'Libraries', icon: FolderOpen },
  { id: 'nodes', label: 'Nodes', icon: Server },
  { id: 'downloads', label: 'Node Downloads', icon: Download },
  { id: 'subtitle-removal', label: 'Subtitle Removal', icon: Eraser },
  { id: 'logging', label: 'Logging', icon: FileText },
  { id: 'appearance', label: 'Appearance', icon: Palette },
  { id: 'developer', label: 'Developer Mode', icon: Code2 },
];

export function SettingsView({
  section,
  onSelectSection,
}: {
  section: SettingsSection;
  onSelectSection: (next: SettingsSection) => void;
}) {
  return (
    <div className="grid items-start gap-6 lg:grid-cols-[210px_minmax(0,1fr)]">
      <nav
        aria-label="Settings categories"
        className="flex flex-row flex-wrap gap-1 rounded-xl border border-neutral-800/80 bg-neutral-950 p-2 lg:flex-col"
      >
        {SETTINGS_NAV.map(({ id, label, icon: Icon }) => {
          const active = section === id;
          return (
            <button
              key={id}
              type="button"
              onClick={() => onSelectSection(id)}
              className={`inline-flex items-center gap-2.5 rounded-lg px-3 py-2 text-left text-xs font-medium transition-colors ${
                active
                  ? 'bg-sky-500/20 text-sky-300'
                  : 'text-neutral-400 hover:bg-neutral-900 hover:text-neutral-200'
              }`}
            >
              <Icon className="h-4 w-4 shrink-0" />
              <span>{label}</span>
            </button>
          );
        })}
      </nav>

      <div className="min-w-0">
        {(section === 'profiles' || section === 'libraries') && <SetupWizard section={section} />}
        {(section === 'nodes' || section === 'downloads') && <DownloadsView section={section} />}
        {(section === 'subtitle-removal') && <SubtitleRemovalView />}
        {section === 'logging' && <LoggingView />}
        {section === 'appearance' && <AppearanceView />}
        {section === 'developer' && <DeveloperView />}
      </div>
    </div>
  );
}
