import { useEffect, useState } from 'react';
import { Download, Server, Copy, Check, Container, Terminal, RefreshCw, Cpu, Zap, Trash2, Save, AlertTriangle, ArrowUpCircle, FolderOpen } from 'lucide-react';
import { api, DownloadBinary, formatBytes, RemoteNode } from '../api';
import { FileBrowserModal } from './FileBrowserModal';

export function DownloadsView({ section = 'all' }: { section?: 'nodes' | 'downloads' | 'all' }) {
  const [binaries, setBinaries] = useState<DownloadBinary[]>([]);
  const [grpcPort, setGrpcPort] = useState<number>(9494);
  const [serverVersion, setServerVersion] = useState<string>('');
  const [nodes, setNodes] = useState<RemoteNode[]>([]);
  const [nameDrafts, setNameDrafts] = useState<Record<string, string>>({});
  const [cacheDrafts, setCacheDrafts] = useState<Record<string, string>>({});
  const [copiedKey, setCopiedKey] = useState<string>('');
  const [dockerGPU, setDockerGPU] = useState<boolean>(true);
  const [dockerDirectMount, setDockerDirectMount] = useState<boolean>(false);
  const [browseNode, setBrowseNode] = useState<RemoteNode | null>(null);

  const load = async () => {
    try {
      const [dl, n] = await Promise.all([api.listDownloads(), api.listNodes()]);
      setBinaries(dl.binaries || []);
      if (dl.grpc_port) setGrpcPort(dl.grpc_port);
      if (dl.server_version) setServerVersion(dl.server_version);
      setNodes(n || []);
    } catch {
      // ignore transient errors
    }
  };

  const saveNodeConfig = async (n: RemoteNode) => {
    const nextName = (nameDrafts[n.node_id] ?? n.hostname ?? n.node_id).trim();
    const nextCache = (cacheDrafts[n.node_id] ?? n.cache_dir ?? '').trim();
    if (nextName && nextName !== (n.hostname || n.node_id)) {
      await api.renameNode(n.node_id, nextName);
    }
    if (nextCache !== (n.cache_dir ?? '')) {
      await api.setNodeCacheDir(n.node_id, nextCache);
    }
    setNameDrafts((prev) => {
      const copy = { ...prev };
      delete copy[n.node_id];
      return copy;
    });
    setCacheDrafts((prev) => {
      const copy = { ...prev };
      delete copy[n.node_id];
      return copy;
    });
    await load();
  };

  const handleDeleteNode = async (n: RemoteNode) => {
    if (n.is_local) return;
    await api.deleteNode(n.node_id);
    await load();
  };

  useEffect(() => {
    load();
    const t = setInterval(load, 5000);
    return () => clearInterval(t);
  }, []);

  const copyText = async (key: string, text: string) => {
    let copied = false;
    if (navigator.clipboard && window.isSecureContext) {
      try {
        await navigator.clipboard.writeText(text);
        copied = true;
      } catch {
        // Fall back to execCommand for non-HTTPS origins.
      }
    }
    if (!copied) {
      try {
        const ta = document.createElement('textarea');
        ta.value = text;
        ta.setAttribute('readonly', '');
        ta.style.position = 'fixed';
        ta.style.left = '-9999px';
        document.body.appendChild(ta);
        ta.select();
        copied = document.execCommand('copy');
        document.body.removeChild(ta);
      } catch {
        // ignore clipboard errors
      }
    }
    if (copied) {
      setCopiedKey(key);
      setTimeout(() => setCopiedKey(''), 2000);
    }
  };

  const serverHost = window.location.hostname || 'localhost';
  const grpcAddr = `${serverHost}:${grpcPort}`;

  const dockerRunCmd = [
    'docker run -d --name squisharr-node --restart unless-stopped',
    '  --entrypoint /usr/local/bin/squisharr-node',
    dockerGPU ? '  --gpus all' : null,
    `  -e SERVER_URL=${grpcAddr}`,
    '  -e SQUISHARR_CACHE_DIR=/cache',
    '  -v ./node-cache:/cache',
    dockerDirectMount ? '  -v /path/to/media:/media' : null,
    '  squisharr:latest',
  ]
    .filter(Boolean)
    .join(' \\\n');

  const dockerComposeYaml = [
    'services:',
    '  squisharr-node:',
    '    image: squisharr:latest',
    '    container_name: squisharr-node',
    '    restart: unless-stopped',
    '    entrypoint: ["/usr/local/bin/squisharr-node"]',
    '    environment:',
    `      - SERVER_URL=${grpcAddr}`,
    '      - SQUISHARR_CACHE_DIR=/cache',
    ...(dockerGPU
      ? [
          '      - NVIDIA_VISIBLE_DEVICES=all',
          '      - NVIDIA_DRIVER_CAPABILITIES=compute,video,utility',
        ]
      : []),
    '    volumes:',
    '      - ./node-cache:/cache',
    ...(dockerDirectMount ? ['      - /path/to/media:/media'] : []),
    ...(dockerGPU
      ? [
          '    deploy:',
          '      resources:',
          '        reservations:',
          '          devices:',
          '            - driver: nvidia',
          '              count: all',
          '              capabilities: [gpu]',
        ]
      : []),
  ].join('\n');

  return (
    <div className="space-y-6">
      {/* Connected Remote Nodes */}
      {(section === 'all' || section === 'nodes') && (
      <section className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-5 space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div>
            <h2 className="text-sm font-semibold text-white flex items-center gap-2">
              <Server className="h-4 w-4 text-sky-400" />
              Remote Nodes
              {serverVersion && (
                <span className="rounded bg-neutral-900 px-2 py-0.5 font-mono text-[11px] font-normal text-neutral-400">
                  Server v{serverVersion}
                </span>
              )}
            </h2>
            <p className="text-xs text-neutral-400 mt-0.5">
              Zero-config automatic gRPC pairing on <span className="font-mono text-neutral-200">{grpcAddr}</span> with automatic NAS direct-mount bypass.
            </p>
          </div>
          <div className="flex items-center gap-2">
            <button
              onClick={load}
              className="inline-flex items-center gap-1.5 rounded-lg border border-neutral-800 bg-black px-3 py-1.5 text-xs text-neutral-300 hover:bg-neutral-900"
            >
              <RefreshCw className="h-3.5 w-3.5" /> Refresh
            </button>
          </div>
        </div>

        <div className="overflow-x-auto rounded-lg border border-neutral-800/80">
          <table className="w-full text-left text-xs">
            <thead className="bg-black/70 text-[11px] uppercase tracking-wider text-neutral-500">
              <tr>
                <th className="px-4 py-2.5">Node Name</th>
                <th className="px-4 py-2.5">Cache Directory</th>
                <th className="px-4 py-2.5">Status</th>
                <th className="px-4 py-2.5">Version</th>
                <th className="px-4 py-2.5">Capabilities</th>
                <th className="px-4 py-2.5">Last Heartbeat</th>
                <th className="px-4 py-2.5 text-right">Actions</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-neutral-800/60">
              {nodes.length === 0 ? (
                <tr>
                  <td colSpan={7} className="px-4 py-6 text-center text-neutral-500">
                    No nodes online yet. Download a binary or launch a remote Docker node below.
                  </td>
                </tr>
              ) : (
                nodes.map((n) => {
                  const nameVal = nameDrafts[n.node_id] ?? n.hostname ?? n.node_id;
                  const cacheVal = cacheDrafts[n.node_id] ?? n.cache_dir ?? '';
                  const dirty = nameVal.trim() !== (n.hostname || n.node_id) || cacheVal.trim() !== (n.cache_dir ?? '');
                  return (
                    <tr key={n.node_id} className="hover:bg-neutral-900/40">
                      <td className="px-4 py-2.5">
                        <input
                          type="text"
                          aria-label={`Node name ${n.node_id}`}
                          value={nameVal}
                          onChange={(e) => setNameDrafts((prev) => ({ ...prev, [n.node_id]: e.target.value }))}
                          className="w-44 rounded-md border border-neutral-800 bg-black px-2.5 py-1 text-xs text-white focus:border-sky-500 focus:outline-none"
                        />
                      </td>
                      <td className="px-4 py-2.5">
                        <div className="flex items-center gap-1.5">
                          <input
                            type="text"
                            aria-label={`Cache directory ${n.node_id}`}
                            value={cacheVal}
                            onChange={(e) => setCacheDrafts((prev) => ({ ...prev, [n.node_id]: e.target.value }))}
                            placeholder="/cache"
                            className="w-40 rounded-md border border-neutral-800 bg-black px-2.5 py-1 font-mono text-xs text-white placeholder:text-neutral-600 focus:border-sky-500 focus:outline-none"
                          />
                          <button
                            type="button"
                            onClick={() => setBrowseNode(n)}
                            title={`Browse cache directory on ${n.hostname || n.node_id}`}
                            aria-label={`Browse cache directory ${n.node_id}`}
                            className="inline-flex items-center rounded-md border border-neutral-800 bg-black p-1 text-neutral-400 hover:bg-neutral-900 hover:text-sky-400"
                          >
                            <FolderOpen className="h-3.5 w-3.5" />
                          </button>
                        </div>
                      </td>
                      <td className="px-4 py-2.5">
                        <span
                          className={`inline-flex items-center gap-1 rounded-full px-2 py-0.5 text-[11px] font-medium ${
                            n.online ? 'bg-emerald-500/15 text-emerald-300' : 'bg-rose-500/15 text-rose-300'
                          }`}
                        >
                          {n.online ? 'Online' : 'Offline'}
                        </span>
                      </td>
                      <td className="px-4 py-2.5">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="font-mono text-neutral-300">{n.version ? `v${n.version}` : 'unknown'}</span>
                          {n.incompatible && (
                            <span className="inline-flex items-center gap-1 rounded bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-medium text-amber-300">
                              <AlertTriangle className="h-3 w-3" /> Incompatible
                            </span>
                          )}
                        </div>
                      </td>
                      <td className="px-4 py-2.5">
                        <div className="flex flex-wrap items-center gap-2 text-neutral-300">
                          <span className="inline-flex items-center gap-1 rounded bg-amber-500/15 px-1.5 py-0.5 text-[11px] text-amber-300">
                            <Cpu className="h-3 w-3" /> CPU ({n.cpu_cores})
                          </span>
                          {(n.capabilities ? n.capabilities.includes('gpu') : n.has_nvenc) && (
                            <span className="inline-flex items-center gap-1 rounded bg-emerald-500/15 px-1.5 py-0.5 text-[11px] text-emerald-300">
                              <Zap className="h-3 w-3" /> GPU
                            </span>
                          )}
                        </div>
                      </td>
                      <td className="px-4 py-2.5 text-neutral-400">
                        {n.last_heartbeat ? new Date(n.last_heartbeat).toLocaleString() : '-'}
                      </td>
                      <td className="px-4 py-2.5 text-right">
                        <div className="inline-flex items-center gap-1.5">
                          {dirty && (
                            <button
                              type="button"
                              onClick={() => saveNodeConfig(n)}
                              className="inline-flex items-center gap-1 rounded-md bg-sky-500/20 px-2.5 py-1 text-xs font-medium text-sky-300 hover:bg-sky-500/30"
                            >
                              <Save className="h-3 w-3" /> Save
                            </button>
                          )}
                          {!n.is_local && (
                            <>
                              {n.online && (
                                <button
                                  type="button"
                                  onClick={() => api.pushNodeUpdate(n.node_id).then(load).catch(() => {})}
                                  className="inline-flex items-center gap-1 rounded-md bg-sky-500/15 px-2 py-1 text-xs font-medium text-sky-300 hover:bg-sky-500/25"
                                >
                                  <ArrowUpCircle className="h-3.5 w-3.5" /> Force Update
                                </button>
                              )}
                              <button
                                type="button"
                                onClick={() => handleDeleteNode(n)}
                                title={`Delete ${n.hostname || n.node_id}`}
                                aria-label={`Delete ${n.hostname || n.node_id}`}
                                className="inline-flex items-center rounded-md bg-rose-500/15 p-1.5 text-rose-300 hover:bg-rose-500/25"
                              >
                                <Trash2 className="h-3.5 w-3.5" />
                              </button>
                            </>
                          )}
                        </div>
                      </td>
                    </tr>
                  );
                })
              )}
            </tbody>
          </table>
        </div>
      </section>
      )}

      {/* Node Binary Downloads (Windows & Linux) */}
      {(section === 'all' || section === 'downloads') && (
      <>
      <section className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-5 space-y-4">
        <div>
          <h2 className="text-sm font-semibold text-white flex items-center gap-2">
            <Download className="h-4 w-4 text-sky-400" />
            Download Node Binaries
          </h2>
          <p className="text-xs text-neutral-400 mt-0.5">
            Standalone <span className="font-mono text-neutral-200">squisharr-node</span> worker binaries for Windows and Linux (requires <span className="font-mono text-neutral-200">ffmpeg</span> in PATH).
          </p>
        </div>

        <div className="grid gap-4 md:grid-cols-2">
          {binaries.map((b) => (
            <div key={b.filename} className="flex items-center justify-between gap-4 rounded-xl border border-neutral-800 bg-black p-4">
              <div className="space-y-1 min-w-0">
                <div className="text-sm font-semibold text-white">{b.label}</div>
                <div className="font-mono text-xs text-neutral-400 truncate">{b.filename}</div>
                <div className="text-[11px] text-neutral-500">
                  {b.available ? formatBytes(b.size_bytes) : 'Not built in current environment'}
                </div>
              </div>
              {b.available ? (
                <a
                  href={b.download_url}
                  download={b.filename}
                  className="inline-flex shrink-0 items-center gap-1.5 rounded-lg bg-sky-500 px-3.5 py-2 text-xs font-semibold text-slate-950 hover:bg-sky-400"
                >
                  <Download className="h-3.5 w-3.5" /> Download
                </a>
              ) : (
                <span className="inline-flex shrink-0 items-center gap-1.5 rounded-lg border border-neutral-800 bg-neutral-900 px-3.5 py-2 text-xs text-neutral-500">
                  Unavailable
                </span>
              )}
            </div>
          ))}
        </div>

        <div className="space-y-3">
          {([
            {
              key: 'win-cli',
              label: 'Windows (PowerShell)',
              cmd: `$env:SERVER_URL="${grpcAddr}"; .\\squisharr-node-windows-amd64.exe`,
            },
            {
              key: 'linux-cli',
              label: 'Linux / macOS (Bash)',
              cmd: `chmod +x ./squisharr-node-linux-amd64 && SERVER_URL="${grpcAddr}" ./squisharr-node-linux-amd64`,
            },
          ] as const).map((item) => (
            <div key={item.key} className="rounded-lg border border-neutral-800 bg-black p-4 space-y-2">
              <div className="flex items-center justify-between">
                <span className="text-xs font-medium text-neutral-300 flex items-center gap-1.5">
                  <Terminal className="h-3.5 w-3.5 text-sky-400" /> {item.label}
                </span>
                <button
                  onClick={() => copyText(item.key, item.cmd)}
                  className="inline-flex items-center gap-1 rounded border border-neutral-800 px-2 py-0.5 text-[11px] text-neutral-300 hover:bg-neutral-900"
                >
                  {copiedKey === item.key ? <Check className="h-3 w-3 text-emerald-400" /> : <Copy className="h-3 w-3" />}
                  {copiedKey === item.key ? 'Copied' : 'Copy'}
                </button>
              </div>
              <pre className="overflow-x-auto text-xs font-mono text-neutral-300 leading-relaxed">{item.cmd}</pre>
            </div>
          ))}
        </div>
      </section>

      {/* Remote Node via Docker Container */}
      <section className="rounded-xl border border-neutral-800/80 bg-neutral-950 p-5 space-y-4">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div>
            <h2 className="text-sm font-semibold text-white flex items-center gap-2">
              <Container className="h-4 w-4 text-sky-400" />
              Remote Node via Docker Container
            </h2>
            <p className="text-xs text-neutral-400 mt-0.5">
              Run <span className="font-mono text-neutral-200">squisharr:latest</span> as a remote worker container with bundled FFmpeg and optional GPU passthrough.
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-4 text-xs text-neutral-300">
            <label className="inline-flex items-center gap-1.5 cursor-pointer">
              <input type="checkbox" checked={dockerGPU} onChange={(e) => setDockerGPU(e.target.checked)} className="rounded border-neutral-700" />
              NVIDIA GPU
            </label>
            <label className="inline-flex items-center gap-1.5 cursor-pointer">
              <input type="checkbox" checked={dockerDirectMount} onChange={(e) => setDockerDirectMount(e.target.checked)} className="rounded border-neutral-700" />
              Direct NAS Mount (/media)
            </label>
          </div>
        </div>

        <div className="grid gap-4 lg:grid-cols-2">
          <div className="rounded-lg border border-neutral-800 bg-black p-4 space-y-2">
            <div className="flex items-center justify-between">
              <span className="text-xs font-medium text-neutral-300">docker run</span>
              <button
                onClick={() => copyText('docker-run', dockerRunCmd)}
                className="inline-flex items-center gap-1 rounded border border-neutral-800 px-2 py-0.5 text-[11px] text-neutral-300 hover:bg-neutral-900"
              >
                {copiedKey === 'docker-run' ? <Check className="h-3 w-3 text-emerald-400" /> : <Copy className="h-3 w-3" />}
                {copiedKey === 'docker-run' ? 'Copied' : 'Copy'}
              </button>
            </div>
            <pre className="overflow-x-auto text-xs font-mono text-neutral-300 leading-relaxed">{dockerRunCmd}</pre>
          </div>

          <div className="rounded-lg border border-neutral-800 bg-black p-4 space-y-2">
            <div className="flex items-center justify-between">
              <span className="text-xs font-medium text-neutral-300">docker-compose.yml</span>
              <button
                onClick={() => copyText('docker-compose', dockerComposeYaml)}
                className="inline-flex items-center gap-1 rounded border border-neutral-800 px-2 py-0.5 text-[11px] text-neutral-300 hover:bg-neutral-900"
              >
                {copiedKey === 'docker-compose' ? <Check className="h-3 w-3 text-emerald-400" /> : <Copy className="h-3 w-3" />}
                {copiedKey === 'docker-compose' ? 'Copied' : 'Copy'}
              </button>
            </div>
            <pre className="overflow-x-auto text-xs font-mono text-neutral-300 leading-relaxed">{dockerComposeYaml}</pre>
          </div>
        </div>
      </section>
      </>
      )}
      <FileBrowserModal
        open={browseNode !== null}
        nodeId={browseNode?.node_id || 'local'}
        nodeLabel={browseNode ? browseNode.hostname || browseNode.node_id : 'Server'}
        initialPath={browseNode ? (cacheDrafts[browseNode.node_id] ?? browseNode.cache_dir ?? '') : ''}
        title="Select Cache Directory"
        onSelect={(chosen) => {
          if (browseNode) {
            setCacheDrafts((prev) => ({ ...prev, [browseNode.node_id]: chosen }));
          }
        }}
        onClose={() => setBrowseNode(null)}
      />
    </div>
  );
}
