export interface AuthStatus {
  enabled: boolean;
  authenticated: boolean;
  username: string;
}

export interface WorkerCounts {
  gpu: number;
  cpu: number;
  io: number;
  paused?: boolean;
  intelligent_queuing?: boolean;
  queue_sort?: string;
  cluster_status_reason?: string;
}

export interface Job {
  id: string;
  file_id: number;
  library_id: number;
  node_id: string;
  worker_type: 'gpu' | 'cpu' | 'io';
  profile_version: number;
  task_diff_json: string;
  ffmpeg_command: string;
  status: 'queued' | 'running' | 'success' | 'failed' | 'skipped';
  exit_code?: number;
  error_summary?: string;
  original_size_bytes: number;
  output_size_bytes?: number;
  verification_json?: string;
  log_path?: string;
  log_size_bytes: number;
  queued_at: string;
  started_at?: string;
  finished_at?: string;
  duration_ms: number;
  has_preview?: boolean;
  preview_ts_sec?: number;
}

export interface EnrichedJob extends Job {
  file_path: string;
  failure_status?: string;
  progress_percent?: number;
  fps?: number;
  speed?: string;
  eta_sec?: number;
  current_size_bytes?: number;
  projected_size_bytes?: number;
  compression_ratio?: number;
  stage?: string;
  bottleneck?: 'gpu' | 'cpu' | 'io' | '';
  video_codec?: string;
  resolution?: string;
  library_name?: string;
  priority?: number;
}

export interface TreemapFileEntry {
  id: number;
  path: string;
  size_bytes: number;
  status: string;
  codec: string;
  width?: number;
  height?: number;
}

export interface LibraryTreemapResponse {
  library_id: number;
  name: string;
  total_bytes: number;
  file_count: number;
  codec_bytes: Record<string, number>;
  files: TreemapFileEntry[];
}

export interface Library {
  id: number;
  name: string;
  paths: string[];
  enabled: boolean;
  profile_id: number;
  auto_delete_failures: boolean;
  thorough_health_check?: boolean;
  output_dir?: string;
  cache_dir?: string;
}

export interface TargetProfile {
  id: number;
  name: string;
  version: number;
  config_json: string;
}

export interface ThroughputPoint {
  bucket: string;
  count: number;
  failed_count?: number;
  saved_bytes: number;
  saved_gb: number;
  work_units?: number;
}

export interface QueueBucketStats {
  worker_type: 'gpu' | 'cpu' | 'io';
  queued_count: number;
  queued_bytes: number;
  avg_bytes_per_sec: number;
  estimated_sec_eta: number;
}

export interface JobStatusCounts {
  queue: number;
  active: number;
  success: number;
  failures: number;
  complete?: number;
}

export interface LibraryProgressItem {
  library_id: number;
  name: string;
  completed: number;
  total: number;
}

export interface LibraryDiskSpaceItem {
  library_id: number;
  name: string;
  path: string;
  total_bytes: number;
  free_bytes: number;
  used_bytes: number;
  error?: string;
}

export interface DashboardStats {
  throughput: ThroughputPoint[];
  queue_buckets: QueueBucketStats[];
  estimated_eta_sec: number;
  total_saved_bytes: number;
  total_completed_count: number;
  library_completed_count?: number;
  library_total_count?: number;
  library_progress?: LibraryProgressItem[];
  library_disk_space?: LibraryDiskSpaceItem[];
  workers: WorkerCounts;
  test_running?: boolean;
  job_counts?: JobStatusCounts;
}

async function req<T>(url: string, init?: RequestInit): Promise<T> {
  const res = await fetch(url, {
    headers: { 'Content-Type': 'application/json', ...(init?.headers || {}) },
    ...init,
  });
  if (!res.ok) {
    const body = await res.json().catch(() => ({}));
    throw new Error(body.error || `HTTP ${res.status}`);
  }
  return res.json() as Promise<T>;
}

export const api = {
  health: () => req<{ status: string; version: string; latest_version?: string; update_available?: boolean }>('/api/health'),
  authStatus: () => req<AuthStatus>('/api/auth/status'),
  login: (username: string, password: string) =>
    req<{ authenticated: boolean }>('/api/auth/login', {
      method: 'POST',
      body: JSON.stringify({ username, password }),
    }),
  logout: () => req('/api/auth/logout', { method: 'POST' }),
  dashboardStats: (granularity: string, mode: 'live' | 'test' = 'live') => {
    const tzOffset = -new Date().getTimezoneOffset();
    return req<DashboardStats>(
      `${mode === 'test' ? '/api/test-mode/stats' : '/api/dashboard/stats'}?granularity=${encodeURIComponent(granularity)}&tz_offset=${tzOffset}`,
    );
  },
  getWorkers: (mode: 'live' | 'test' = 'live') =>
    req<WorkerCounts>(mode === 'test' ? '/api/test-mode/workers' : '/api/workers'),
  setWorkers: (counts: WorkerCounts, mode: 'live' | 'test' = 'live') =>
    req<WorkerCounts>(mode === 'test' ? '/api/test-mode/workers' : '/api/workers', {
      method: 'PUT',
      body: JSON.stringify(counts),
    }),
  setWorkersPaused: (paused: boolean, mode: 'live' | 'test' = 'live') =>
    req<WorkerCounts>(mode === 'test' ? '/api/test-mode/workers/paused' : '/api/workers/paused', {
      method: 'POST',
      body: JSON.stringify({ paused }),
    }),
  setIntelligentQueuing: (enabled: boolean) =>
    req<WorkerCounts>('/api/workers/intelligent-queuing', {
      method: 'POST',
      body: JSON.stringify({ enabled }),
    }),
  setQueueSort: (sort: string) =>
    req<WorkerCounts>('/api/workers/queue-sort', {
      method: 'POST',
      body: JSON.stringify({ sort }),
    }),
  jobsByTab: (tab: 'queue' | 'active' | 'success' | 'failures' | 'complete', mode: 'live' | 'test' = 'live', q?: string) => {
    const base = mode === 'test' ? `/api/test-mode/jobs/${tab}` : `/api/jobs/${tab}`;
    const trimmed = q?.trim();
    return req<EnrichedJob[]>(trimmed ? `${base}?q=${encodeURIComponent(trimmed)}` : base);
  },
  prioritizeJobs: (jobIds: string[], reset = false) =>
    req<{ status: string; count: number }>('/api/jobs/prioritize', {
      method: 'POST',
      body: JSON.stringify({ job_ids: jobIds, reset }),
    }),
  requeueJob: (id: string) => req(`/api/jobs/${id}/requeue`, { method: 'POST' }),
  requeueAll: (is_test: boolean) =>
    req<{ status: string; count: number }>('/api/jobs/requeue-all', {
      method: 'POST',
      body: JSON.stringify({ is_test }),
    }),
  ignoreAll: (is_test: boolean) =>
    req<{ status: string; count: number }>('/api/jobs/ignore-all', {
      method: 'POST',
      body: JSON.stringify({ is_test }),
    }),
  cancelJob: (id: string) => req(`/api/jobs/${id}/cancel`, { method: 'POST' }),
  ignoreJob: (id: string) => req(`/api/jobs/${id}/ignore`, { method: 'POST' }),
  deleteJobSource: (id: string) =>
    req<{ status: string; path: string }>(`/api/jobs/${id}/source`, { method: 'DELETE' }),
  fileHistory: (fileId: number, mode: 'live' | 'test' = 'live') =>
    req<Job[]>(`/api/files/${fileId}/history?is_test=${mode === 'test'}`),
  jobLog: (jobId: string) => req<{ job_id: string; log: string }>(`/api/jobs/${jobId}/log`),
  listProfiles: () => req<TargetProfile[]>('/api/profiles'),
  createProfile: (name: string, config_json: string) =>
    req<TargetProfile>('/api/profiles', { method: 'POST', body: JSON.stringify({ name, config_json }) }),
  updateProfile: (id: number, name: string, config_json?: string) =>
    req<TargetProfile>(`/api/profiles/${id}`, { method: 'PUT', body: JSON.stringify({ name, config_json }) }),
  deleteProfile: (id: number) => req(`/api/profiles/${id}`, { method: 'DELETE' }),
  listLibraries: () => req<Library[]>('/api/libraries'),
  createLibrary: (lib: Omit<Library, 'id'>) =>
    req<Library>('/api/libraries', { method: 'POST', body: JSON.stringify(lib) }),
  updateLibrary: (lib: Library) =>
    req<Library>(`/api/libraries/${lib.id}`, { method: 'PUT', body: JSON.stringify(lib) }),
  deleteLibrary: (id: number) => req(`/api/libraries/${id}`, { method: 'DELETE' }),
  scanLibrary: (id: number) => req<{ status: string; library_id: number }>(`/api/libraries/${id}/scan`, { method: 'POST' }),
  libraryTreemap: (id: number) => req<LibraryTreemapResponse>(`/api/libraries/${id}/treemap`),
  getScanStatus: () => req<ScanStatus>('/api/libraries/scan-status'),
  browseFS: (nodeId = 'local', path = '') =>
    req<BrowseResult>(`/api/fs/browse?node_id=${encodeURIComponent(nodeId)}&path=${encodeURIComponent(path)}`),
  testModeSignatures: (libraryId: number) =>
    req<{ library_id: number; unique_signatures: number; probed_files: number }>(
      `/api/test-mode/signatures?library_id=${libraryId}`,
    ),
  runTestMode: (payload: {
    library_id: number;
    profile_id: number;
    output_dir: string;
    exclude_file_ids: number[];
  }) =>
    req<{ queued: number; selected_file_ids: number[]; unique_signatures: number }>('/api/test-mode/run', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  stopTestMode: () => req<{ stopped: boolean; stopped_jobs: number }>('/api/test-mode/stop', { method: 'POST' }),
  clearTestJobs: () => req('/api/test-mode/clear', { method: 'POST' }),
  sampleLibraryStatus: () => req<SampleLibraryProgress>('/api/test-mode/sample-library'),
  generateSampleLibrary: (dir: string, duration_sec?: number, total_count?: number) =>
    req<SampleLibraryProgress>('/api/test-mode/sample-library', {
      method: 'POST',
      body: JSON.stringify({ dir, duration_sec, total_count }),
    }),
  listNodes: () => req<RemoteNode[]>('/api/nodes'),
  setNodeWorkers: (id: string, counts: WorkerCounts) =>
    req<WorkerCounts>(`/api/nodes/${encodeURIComponent(id)}/workers`, {
      method: 'PUT',
      body: JSON.stringify(counts),
    }),
  setNodePaused: (id: string, paused: boolean) =>
    req<{ node_id: string; paused: boolean }>(`/api/nodes/${encodeURIComponent(id)}/paused`, {
      method: 'POST',
      body: JSON.stringify({ paused }),
    }),
  setNodeCacheDir: (id: string, cache_dir: string) =>
    req<{ node_id: string; cache_dir: string }>(`/api/nodes/${encodeURIComponent(id)}/cache-dir`, {
      method: 'PUT',
      body: JSON.stringify({ cache_dir }),
    }),
  setNodeCacheInput: (id: string, cache_input: boolean) =>
    req<{ node_id: string; cache_input: boolean }>(`/api/nodes/${encodeURIComponent(id)}/cache-input`, {
      method: 'PUT',
      body: JSON.stringify({ cache_input }),
    }),
  renameNode: (id: string, name: string) =>
    req<{ node_id: string; name: string }>(`/api/nodes/${encodeURIComponent(id)}/name`, {
      method: 'PUT',
      body: JSON.stringify({ name }),
    }),
  deleteNode: (id: string) =>
    req<{ status: string }>(`/api/nodes/${encodeURIComponent(id)}`, { method: 'DELETE' }),
  setNodeMaxWorkers: (id: string, workers: WorkerCounts) =>
    req<WorkerCounts>(`/api/nodes/${encodeURIComponent(id)}/max-workers`, {
      method: 'PUT',
      body: JSON.stringify(workers),
    }),
  nodesUtilization: (window: '5m' | '15m' | '1h' | '3h' | '1d' = '5m') =>
    req<NodeUtilizationResponse>(`/api/nodes/utilization?window=${encodeURIComponent(window)}`),
  setNodeAutoUpdate: (id: string, auto_update: boolean) =>
    req<{ node_id: string; auto_update: boolean }>(`/api/nodes/${encodeURIComponent(id)}/auto-update`, {
      method: 'PUT',
      body: JSON.stringify({ auto_update }),
    }),
  setNodeAutoWorkers: (id: string, auto_workers: boolean) =>
    req<{ node_id: string; auto_workers: boolean; effective_auto_workers: boolean }>(
      `/api/nodes/${encodeURIComponent(id)}/auto-workers`,
      {
        method: 'PUT',
        body: JSON.stringify({ auto_workers }),
      },
    ),
  setNodeLaunchSettings: (id: string, payload: { run_on_startup: boolean; run_as_service: boolean; run_mode: 'windowed' | 'tray' }) =>
    req<{ node_id: string; run_on_startup: boolean; run_as_service: boolean; run_mode: 'windowed' | 'tray' }>(
      `/api/nodes/${encodeURIComponent(id)}/launch-settings`,
      {
        method: 'PUT',
        body: JSON.stringify(payload),
      },
    ),
  setNodeVSR: (id: string, vsr_enabled: boolean) =>
    req<{ node_id: string; vsr_enabled: boolean }>(
      `/api/nodes/${encodeURIComponent(id)}/vsr`,
      {
        method: 'PUT',
        body: JSON.stringify({ vsr_enabled }),
      },
    ),
  setNodeOverflow: (id: string, payload: { allow_cpu_for_gpu: boolean; allow_gpu_for_cpu: boolean }) =>
    req<{ node_id: string; allow_cpu_for_gpu: boolean; allow_gpu_for_cpu: boolean }>(
      `/api/nodes/${encodeURIComponent(id)}/overflow`,
      {
        method: 'PUT',
        body: JSON.stringify(payload),
      },
    ),
  setNodeSchedule: (id: string, payload: NodeSchedule) =>
    req<{ status: string; node_id: string; schedule: NodeSchedule }>(
      `/api/nodes/${encodeURIComponent(id)}/schedule`,
      {
        method: 'PUT',
        body: JSON.stringify(payload),
      },
    ),
  pushNodeUpdate: (id: string) =>
    req<{ status: string; node_id: string; target_version: string; filename: string }>(
      `/api/nodes/${encodeURIComponent(id)}/update`,
      { method: 'POST' },
    ),
  listDownloads: () => req<DownloadsResponse>('/api/downloads'),
  getSettings: () => req<{ job_history_granularity?: string; vsr_sidecar_url?: string; ui_theme?: string }>('/api/settings'),
  updateSettings: (payload: { job_history_granularity?: string; vsr_sidecar_url?: string; ui_theme?: string }) =>
    req<{ job_history_granularity?: string; vsr_sidecar_url?: string; ui_theme?: string }>('/api/settings', {
      method: 'PUT',
      body: JSON.stringify(payload),
    }),
  searchLibraryFiles: (q = '', limit = 50) =>
    req<
      Array<{
        id: number;
        library_id: number;
        library_name: string;
        filename: string;
        path: string;
        size_bytes: number;
        status: string;
      }>
    >(`/api/libraries/files?q=${encodeURIComponent(q)}&limit=${limit}`),
  vsrHealth: () =>
    req<{
      configured: boolean;
      reachable: boolean;
      node_vsr_ready?: boolean;
      node_vsr_enabled?: boolean;
      url?: string;
      status?: number;
      error?: string;
      details?: { ok?: boolean; model?: string; detector?: string; device?: string; vsr_ready?: boolean };
    }>('/api/tools/vsr/health'),
  enqueueVSR: (file_id: number, subtitle_region?: string) =>
    req<{ job_id: string; file_id: number; filename: string }>('/api/tools/vsr/enqueue', {
      method: 'POST',
      body: JSON.stringify(subtitle_region ? { file_id, subtitle_region } : { file_id }),
    }),
  getTriviaStatus: () => req<TriviaStatus>('/api/trivia/status'),
  getTriviaRound: (
    difficulty: 'easy' | 'medium' | 'hard' = 'medium',
    mode: 'high_score' | 'classic' = 'high_score',
  ) =>
    req<TriviaRound>(
      `/api/trivia/round?difficulty=${encodeURIComponent(difficulty)}&mode=${encodeURIComponent(mode)}`,
    ),
  submitTriviaHighScore: (score: number, difficulty: 'easy' | 'medium' | 'hard') =>
    req<{ high_score: number; high_scores: Record<string, number>; is_new_record: boolean }>('/api/trivia/high-score', {
      method: 'POST',
      body: JSON.stringify({ score, difficulty }),
    }),
  getLoggingSettings: () => req<LoggingSettings>('/api/settings/logging'),
  updateLoggingSettings: (payload: { max_logs_per_file: number }) =>
    req<LoggingSettingsUpdateResponse>('/api/settings/logging', {
      method: 'PUT',
      body: JSON.stringify(payload),
    }),
};

export interface TriviaQuestion {
  job_id: string;
  image_url: string;
  title: string;
  options: string[];
  correct_index: number;
  difficulty: 'easy' | 'medium' | 'hard' | string;
  obscurity?: number;
  points: number;
  kind: string;
}

export interface TriviaStatus {
  unlocked: boolean;
  ready_count: number;
  required_count: number;
  high_score?: number;
  high_scores?: Record<string, number>;
}

export interface TriviaRound {
  unlocked?: boolean;
  ready_count?: number;
  required_count?: number;
  mode?: 'high_score' | 'classic' | string;
  difficulty?: string;
  questions: TriviaQuestion[];
  total_possible_points: number;
}

export interface LoggingSettings {
  max_logs_per_file: number;
  log_count: number;
  preview_count?: number;
  log_total_bytes: number;
}

export interface LoggingSettingsUpdateResponse extends LoggingSettings {
  pruned: number;
}

export type ScheduleSlotMode = 'full' | 'off' | 'custom';

export interface NodeScheduleSlot {
  mode: ScheduleSlotMode;
  gpu?: number;
  cpu?: number;
  io?: number;
}

export interface NodeSchedule {
  enabled: boolean;
  tz_offset_min?: number;
  days: NodeScheduleSlot[][];
}

export function createDefaultNodeSchedule(): NodeSchedule {
  return {
    enabled: false,
    tz_offset_min: new Date().getTimezoneOffset(),
    days: Array.from({ length: 7 }, () =>
      Array.from({ length: 24 }, (): NodeScheduleSlot => ({ mode: 'full' })),
    ),
  };
}

export interface RemoteNode {
  node_id: string;
  hostname: string;
  version?: string;
  os?: string;
  arch?: string;
  incompatible?: boolean;
  auto_update?: boolean;
  run_on_startup?: boolean;
  run_as_service?: boolean;
  vsr_enabled?: boolean;
  vsr_status?: 'not_installed' | 'installing' | 'installed' | 'uninstalling' | 'error' | string;
  vsr_error?: string;
  vsr_stage?: string;
  vsr_progress?: number;
  run_mode?: 'windowed' | 'tray';
  allow_cpu_for_gpu?: boolean;
  allow_gpu_for_cpu?: boolean;
  auto_workers?: boolean;
  effective_auto_workers?: boolean;
  effective_workers?: WorkerCounts;
  schedule?: NodeSchedule;
  schedule_state?: 'active' | 'scheduled_off' | 'throttled' | string;
  status_reason?: string;
  update_pending?: boolean;
  is_local: boolean;
  cpu_cores: number;
  has_nvenc: boolean;
  nvenc_codecs?: string[];
  capabilities?: string[];
  cache_dir?: string;
  cache_input?: boolean;
  cache_free_bytes: number;
  online: boolean;
  paused: boolean;
  workers: WorkerCounts;
  max_workers?: WorkerCounts;
  last_heartbeat: string;
  network_mbps: number;
}

export interface DownloadBinary {
  filename: string;
  os: string;
  arch: string;
  label: string;
  available: boolean;
  size_bytes: number;
  download_url: string;
}

export interface DownloadsResponse {
  grpc_port: number;
  server_version?: string;
  binaries: DownloadBinary[];
}

export interface NodeUtilizationResponse {
  nodes: { node_id: string; label: string }[];
  series: Record<string, string | number>[];
}

export interface BrowseEntry {
  name: string;
  path: string;
  is_dir: boolean;
}

export interface BrowseResult {
  current_path: string;
  parent_path?: string;
  os: string;
  entries: BrowseEntry[];
}

export interface ScanStatus {
  active: boolean;
  library_id: number;
  library_name: string;
  scanned: number;
  total: number;
  probed: number;
  cached: number;
  errors: number;
  queued: number;
  current_file?: string;
  done?: boolean;
  error?: string;
  updated_at: string;
}

export interface SampleLibraryProgress {
  running: boolean;
  dir: string;
  completed: number;
  total: number;
  error?: string;
}

export interface TestSampleResult {
  file_id: number;
  input_path: string;
  output_path: string;
  signature: {
    container: string;
    video_codec: string;
    height_bucket: string;
    dynamic_range: string;
    audio_codec: string;
    sub_type: string;
  };
  original_bytes: number;
  output_bytes: number;
  duration_sec: number;
  elapsed_ms: number;
  ffmpeg_command: string;
  error?: string;
}

export function formatBytes(bytes?: number): string {
  if (!bytes || bytes <= 0) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  const i = Math.min(Math.floor(Math.log(bytes) / Math.log(1024)), units.length - 1);
  return `${(bytes / Math.pow(1024, i)).toFixed(i === 0 ? 0 : 2)} ${units[i]}`;
}

export function formatDurationSec(sec: number): string {
  if (!sec || sec <= 0) return '0s';
  const h = Math.floor(sec / 3600);
  const m = Math.floor((sec % 3600) / 60);
  const s = Math.floor(sec % 60);
  if (h > 0) return `${h}h ${m}m`;
  if (m > 0) return `${m}m ${s}s`;
  return `${s}s`;
}
