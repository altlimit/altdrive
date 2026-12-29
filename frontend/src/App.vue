<script setup lang="ts">
import { onMounted, onUnmounted, ref } from "vue";
import {
  driveApi,
  type CloudConfig,
  type DeviceStatus,
  type MountSummary,
  type ShareSummary,
} from "./api";

type Tab = "shares" | "mounts" | "cloud";

const activeTab = ref<Tab>("shares");
const status = ref<DeviceStatus | null>(null);
const shares = ref<ShareSummary[]>([]);
const mounts = ref<MountSummary[]>([]);
const notice = ref("");
const errorMsg = ref("");
const copiedId = ref("");

// Share form
const shareDir = ref("");
const shareName = ref("");
const shareReadOnly = ref(false);

// Mount form
const pairTicket = ref("");
const mountTarget = ref("");
const mountBackend = ref("auto");

// Cloud settings form
const cloudForm = ref<CloudConfig>({
  base_url: "https://api.altengine.net",
  api_key: "",
  channel_instance: "",
  blob_instance: "",
});

let pollTimer: number | undefined;

function formatBytes(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KiB`;
  if (n < 1024 * 1024 * 1024) return `${(n / (1024 * 1024)).toFixed(1)} MiB`;
  return `${(n / (1024 * 1024 * 1024)).toFixed(2)} GiB`;
}

function transportLabel(kind: MountSummary["transport_kind"]): string {
  if (kind === "lan_quic") return "P2P LAN (QUIC)";
  if (kind === "wan_quic") return "P2P WAN (QUIC)";
  return "AltEngine Relay (E2EE)";
}

async function refresh() {
  if (!driveApi.isDesktop()) return;
  try {
    const [st, sh, mn] = await Promise.all([
      driveApi.getStatus(),
      driveApi.listShares(),
      driveApi.listMounts(),
    ]);
    status.value = st;
    shares.value = sh ?? [];
    mounts.value = mn ?? [];
    if (!cloudForm.value.channel_instance && st.cloud_config.channel_instance) {
      cloudForm.value = { ...st.cloud_config };
    }
  } catch (e) {
    errorMsg.value = String(e);
  }
}

async function createShare() {
  errorMsg.value = "";
  notice.value = "";
  if (!shareDir.value.trim()) {
    errorMsg.value = "Enter a local folder path to share.";
    return;
  }
  try {
    const created = await driveApi.shareFolder({
      root_dir: shareDir.value.trim(),
      name: shareName.value.trim(),
      read_only: shareReadOnly.value,
    });
    shareDir.value = "";
    shareName.value = "";
    notice.value = `Shared "${created.name}". Copy the pairing ticket to mount on another device.`;
    await refresh();
  } catch (e) {
    errorMsg.value = String(e);
  }
}

async function stopShare(id: string) {
  errorMsg.value = "";
  try {
    await driveApi.stopShare(id);
    notice.value = "Stopped sharing folder.";
    await refresh();
  } catch (e) {
    errorMsg.value = String(e);
  }
}

async function mountShare() {
  errorMsg.value = "";
  notice.value = "";
  if (!pairTicket.value.trim() || !mountTarget.value.trim()) {
    errorMsg.value = "Provide both a pairing ticket and a local mount folder or drive letter.";
    return;
  }
  try {
    const m = await driveApi.pairAndMount({
      ticket: pairTicket.value.trim(),
      target: mountTarget.value.trim(),
      backend: mountBackend.value,
    });
    pairTicket.value = "";
    mountTarget.value = "";
    notice.value = `Mounted "${m.share_name}" at ${m.target} via ${transportLabel(m.transport_kind)}.`;
    await refresh();
  } catch (e) {
    errorMsg.value = String(e);
  }
}

async function unmountShare(id: string) {
  errorMsg.value = "";
  try {
    await driveApi.unmount(id);
    notice.value = "Unmounted remote drive.";
    await refresh();
  } catch (e) {
    errorMsg.value = String(e);
  }
}

async function saveCloud() {
  errorMsg.value = "";
  notice.value = "";
  try {
    await driveApi.updateCloudConfig({ ...cloudForm.value });
    notice.value = "Saved AltEngine Cloud relay & backup configuration.";
    await refresh();
  } catch (e) {
    errorMsg.value = String(e);
  }
}

async function copyTicket(s: ShareSummary) {
  try {
    await navigator.clipboard.writeText(s.ticket);
    copiedId.value = s.id;
    setTimeout(() => {
      if (copiedId.value === s.id) copiedId.value = "";
    }, 2000);
  } catch {
    errorMsg.value = "Clipboard access unavailable; select the ticket manually.";
  }
}

onMounted(() => {
  void refresh();
  pollTimer = window.setInterval(refresh, 2500);
});

onUnmounted(() => {
  if (pollTimer !== undefined) window.clearInterval(pollTimer);
});
</script>

<template>
  <div class="shell">
    <header class="topbar">
      <div class="brand">
        <span class="logo" aria-hidden="true">AD</span>
        <div>
          <h1>AltDrive</h1>
          <p class="subtitle">Open-source P2P Virtual Drive · by AltEngine</p>
        </div>
      </div>
      <div class="device-pill" v-if="status">
        <span class="dot" aria-hidden="true"></span>
        <span class="mono">{{ status.device_id }}</span>
      </div>
    </header>

    <nav class="tabs" aria-label="Primary sections">
      <button type="button" :class="{ active: activeTab === 'shares' }" @click="activeTab = 'shares'">
        Shared Folders ({{ shares.length }})
      </button>
      <button type="button" :class="{ active: activeTab === 'mounts' }" @click="activeTab = 'mounts'">
        Mounted Drives ({{ mounts.length }})
      </button>
      <button type="button" :class="{ active: activeTab === 'cloud' }" @click="activeTab = 'cloud'">
        AltEngine Relay &amp; Backup
      </button>
    </nav>

    <div aria-live="polite" class="banners">
      <p v-if="notice" class="banner ok">{{ notice }}</p>
      <p v-if="errorMsg" class="banner err" role="alert">{{ errorMsg }}</p>
    </div>

    <main class="content">
      <section v-if="activeTab === 'shares'" aria-labelledby="shares-heading">
        <h2 id="shares-heading">Share a Local Folder</h2>
        <form class="card form-grid" @submit.prevent="createShare">
          <label>
            <span>Folder Path</span>
            <input v-model="shareDir" type="text" placeholder="/home/you/Projects or C:\Users\you\Projects" required />
          </label>
          <label>
            <span>Display Name (optional)</span>
            <input v-model="shareName" type="text" placeholder="Projects" />
          </label>
          <label class="checkbox-row">
            <input v-model="shareReadOnly" type="checkbox" />
            <span>Read-only share</span>
          </label>
          <button type="submit" class="btn primary">Start Sharing</button>
        </form>

        <div class="list" v-if="shares.length">
          <article v-for="s in shares" :key="s.id" class="card item">
            <div class="item-head">
              <div>
                <h3>{{ s.name }}</h3>
                <p class="mono muted">{{ s.root_dir }}</p>
              </div>
              <div class="badges">
                <span class="badge">{{ s.read_only ? "Read-Only" : "Read-Write" }}</span>
                <span class="badge accent">{{ s.relay_ready ? "P2P + Relay Ready" : "P2P Only" }}</span>
                <span class="badge">{{ s.peers }} peer(s)</span>
              </div>
            </div>
            <div class="stats-row">
              <span>Sent: {{ formatBytes(s.bytes_sent) }}</span>
              <span>Received: {{ formatBytes(s.bytes_recv) }}</span>
              <span class="mono">UDP {{ s.listen_addr }}</span>
            </div>
            <div class="ticket-row">
              <input :value="s.ticket" readonly aria-label="Pairing ticket URI" class="mono" />
              <button type="button" class="btn" @click="copyTicket(s)">
                {{ copiedId === s.id ? "Copied!" : "Copy Ticket" }}
              </button>
              <button type="button" class="btn danger" @click="stopShare(s.id)">Stop</button>
            </div>
          </article>
        </div>
        <p v-else class="empty">No folders shared yet. Share any folder above to generate a signed P2P pairing ticket.</p>
      </section>

      <section v-else-if="activeTab === 'mounts'" aria-labelledby="mounts-heading">
        <h2 id="mounts-heading">Pair &amp; Mount a Remote Folder</h2>
        <form class="card form-grid" @submit.prevent="mountShare">
          <label>
            <span>Pairing Ticket</span>
            <input v-model="pairTicket" type="text" placeholder="altdrive://pair/..." required class="mono" />
          </label>
          <label>
            <span>Mount Target (Folder or Drive Letter)</span>
            <input v-model="mountTarget" type="text" placeholder="~/Drives/Projects or Z:" required />
          </label>
          <label>
            <span>Mount Backend</span>
            <select v-model="mountBackend">
              <option value="auto">Auto (Native FUSE / OS Mount)</option>
              <option value="webdav">Zero-Driver Loopback (WebDAV)</option>
            </select>
          </label>
          <button type="submit" class="btn primary">Pair &amp; Mount</button>
        </form>

        <div class="list" v-if="mounts.length">
          <article v-for="m in mounts" :key="m.id" class="card item">
            <div class="item-head">
              <div>
                <h3>{{ m.share_name }}</h3>
                <p class="mono muted">{{ m.target || m.loopback_url }}</p>
              </div>
              <div class="badges">
                <span class="badge accent">{{ transportLabel(m.transport_kind) }}</span>
                <span class="badge">{{ m.backend }}</span>
              </div>
            </div>
            <div class="stats-row">
              <span>Streamed: {{ formatBytes(m.metrics.bytes_downloaded) }}</span>
              <span>Cache: {{ formatBytes(m.metrics.cached_bytes) }} ({{ m.metrics.cache_hits }} hits)</span>
              <button type="button" class="btn danger" @click="unmountShare(m.id)">Unmount</button>
            </div>
          </article>
        </div>
        <p v-else class="empty">No remote shares mounted. Paste a ticket from another machine to mount it as a local folder or drive.</p>
      </section>

      <section v-else aria-labelledby="cloud-heading">
        <h2 id="cloud-heading">AltEngine Cloud Relay &amp; Encrypted Backups</h2>
        <p class="muted intro">
          Optional: connect an AltEngine project (or self-hosted <code>altengine dev</code>) to enable
          end-to-end encrypted <strong>ChannelStream</strong> NAT fallback when direct UDP P2P is blocked,
          and zero-knowledge <strong>Blob</strong> backups for offline availability.
        </p>
        <form class="card form-grid" @submit.prevent="saveCloud">
          <label>
            <span>AltEngine API URL</span>
            <input v-model="cloudForm.base_url" type="url" placeholder="https://api.altengine.net" />
          </label>
          <label>
            <span>API Key</span>
            <input v-model="cloudForm.api_key" type="password" placeholder="ae_..." />
          </label>
          <label>
            <span>Channel Instance (Binary Stream Relay)</span>
            <input v-model="cloudForm.channel_instance" type="text" placeholder="drive-relay" />
          </label>
          <label>
            <span>Blob Instance (E2EE Cloud Backups)</span>
            <input v-model="cloudForm.blob_instance" type="text" placeholder="drive-backups" />
          </label>
          <button type="submit" class="btn primary">Save Cloud Settings</button>
        </form>
      </section>
    </main>
  </div>
</template>
