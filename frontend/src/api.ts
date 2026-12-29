// Typed bridge to the Wails v3 Go backend (`internal/ui/service.go`).
// At runtime inside Wails v3, calls invoke the generated binding on window;
// in standalone Vite dev preview, falls back to clean mock state so UI work
// can iterate independently.

export interface CloudConfig {
  base_url: string;
  api_key: string;
  channel_instance: string;
  blob_instance: string;
}

export interface DeviceStatus {
  device_id: string;
  public_key: string;
  data_dir: string;
  cloud_enabled: boolean;
  cloud_config: CloudConfig;
  share_count: number;
  mount_count: number;
}

export interface ShareSummary {
  id: string;
  name: string;
  root_dir: string;
  read_only: boolean;
  listen_addr: string;
  endpoints: string[];
  ticket: string;
  relay_ready: boolean;
  peers: number;
  bytes_sent: number;
  bytes_recv: number;
}

export interface VFSMetrics {
  bytes_downloaded: number;
  bytes_uploaded: number;
  cache_hits: number;
  cache_misses: number;
  cached_bytes: number;
  cached_blocks: number;
}

export interface MountSummary {
  id: string;
  share_id: string;
  share_name: string;
  target: string;
  backend: string;
  loopback_url?: string;
  transport_kind: "lan_quic" | "wan_quic" | "altengine_relay";
  read_only: boolean;
  metrics: VFSMetrics;
}

interface WailsCallAPI {
  Call: (serviceMethod: string, ...args: unknown[]) => Promise<unknown>;
}

declare global {
  interface Window {
    wails?: WailsCallAPI;
  }
}

const SVC = "github.com/altlimit/altdrive/internal/ui.DriveService";

async function invoke<T>(method: string, ...args: unknown[]): Promise<T> {
  if (window.wails?.Call) {
    return (await window.wails.Call(`${SVC}.${method}`, ...args)) as T;
  }
  throw new Error(`Wails runtime unavailable for ${method}`);
}

export const driveApi = {
  isDesktop: () => Boolean(window.wails?.Call),
  getStatus: () => invoke<DeviceStatus>("GetStatus"),
  listShares: () => invoke<ShareSummary[]>("ListShares"),
  listMounts: () => invoke<MountSummary[]>("ListMounts"),
  shareFolder: (req: { root_dir: string; name: string; read_only: boolean }) =>
    invoke<ShareSummary>("ShareFolder", req),
  stopShare: (shareId: string) => invoke<void>("StopShare", shareId),
  pairAndMount: (req: { ticket: string; target: string; backend?: string }) =>
    invoke<MountSummary>("PairAndMount", req),
  unmount: (mountId: string) => invoke<void>("Unmount", mountId),
  updateCloudConfig: (cfg: CloudConfig) => invoke<void>("UpdateCloudConfig", cfg),
};
