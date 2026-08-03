<script lang="ts">
  import { onMount } from "svelte";
  import { api } from "../lib/ipc";
  import type {
    TunnelState,
    DiscoveredTunnel,
    WireGuardConfig,
    Config,
    StatusResponse,
  } from "../../wailsjs/go/models";

  // `status` is the live StatusResponse pushed by App.svelte (its `wireguard`
  // field carries TunnelState[]); the config draft (enabled/poll/dns/tunnels
  // form) is loaded separately via api.getConfig() in load().
  export let status: StatusResponse | null = null;

  let tunnels: TunnelState[] = [];
  let discovered: DiscoveredTunnel[] = [];
  let busy = false;
  let scanning = false;
  let err = "";

  // Editable config draft (name + domain list).
  let draft: { name: string; endpointDomain: string; enabled: boolean }[] = [];
  let enabled = false;
  let poll = 30;
  let cooldown = 60;
  let dns = "223.5.5.5,119.29.29.29";

  $: liveTunnels = status?.wireguard ?? tunnels;

  async function load() {
    err = "";
    try {
      const cfg = (await api.getConfig()) as Config;
      const wg = cfg.wireguard;
      enabled = !!wg?.enabled;
      poll = wg?.pollIntervalSeconds ?? 30;
      cooldown = wg?.reconnectCooldownSeconds ?? 60;
      dns = (wg?.dnsServers ?? ["223.5.5.5", "119.29.29.29"]).join(",");
      draft = (wg?.tunnels ?? []).map((t: any) => ({
        name: t.name, endpointDomain: t.endpointDomain, enabled: t.enabled ?? true,
      }));
      tunnels = (await api.getWireGuardStatus().catch(() => [])) as TunnelState[];
    } catch (e: any) {
      err = e?.message ?? String(e);
    }
  }

  async function scan() {
    scanning = true; err = "";
    try {
      discovered = await api.scanTunnels();
      // Pre-fill draft rows for tunnels not already present.
      const have = new Set(draft.map((d) => d.name));
      for (const d of discovered) {
        if (!have.has(d.name)) {
          draft = [...draft, { name: d.name, endpointDomain: d.endpointDomain, enabled: true }];
        }
      }
    } catch (e: any) { err = e?.message ?? String(e); }
    finally { scanning = false; }
  }

  async function save() {
    busy = true; err = "";
    try {
      const cfg: WireGuardConfig = {
        enabled,
        pollIntervalSeconds: Number(poll) || 30,
        reconnectCooldownSeconds: Number(cooldown) || 60,
        dnsServers: dns.split(",").map((s) => s.trim()).filter(Boolean),
        tunnels: draft
          .filter((d) => d.name && d.endpointDomain)
          .map((d) => ({ name: d.name, endpointDomain: d.endpointDomain, enabled: d.enabled })),
      };
      await api.saveWireGuardConfig(cfg);
      await load();
    } catch (e: any) {
      err = e?.message ?? String(e);
    } finally { busy = false; }
  }

  async function reconnect(name: string) {
    try { await api.reconnectTunnel(name); await load(); }
    catch (e: any) { err = e?.message ?? String(e); }
  }

  function addRow() { draft = [...draft, { name: "", endpointDomain: "", enabled: true }]; }
  function removeRow(i: number) { draft = draft.filter((_, idx) => idx !== i); }

  onMount(load);
</script>

<div class="page">
  <h2>WireGuard DDNS 自动重连</h2>
  <p class="muted">监控隧道 Endpoint 域名的 IP，变化时自动重启隧道服务，免去 DDNS 变更后手动重连。</p>

  <section class="card">
    <label class="row"><input type="checkbox" bind:checked={enabled} /> 启用自动重连</label>
    <div class="grid">
      <label>轮询间隔(秒) <input type="number" min="10" max="3600" bind:value={poll} disabled={!enabled} /></label>
      <label>重连冷却(秒) <input type="number" min="0" max="3600" bind:value={cooldown} disabled={!enabled} /></label>
      <label class="span2">DNS 服务器(逗号分隔) <input type="text" bind:value={dns} disabled={!enabled} /></label>
    </div>
  </section>

  <section class="card">
    <div class="card-head">
      <strong>监控的隧道</strong>
      <div>
        <button on:click={scan} disabled={scanning}>{scanning ? "扫描中…" : "扫描隧道"}</button>
        <button on:click={addRow}>新增</button>
      </div>
    </div>
    {#each draft as row, i}
      <div class="tun-row">
        <input placeholder="隧道名 wg0" bind:value={row.name} />
        <input placeholder="域名 home.example.com" bind:value={row.endpointDomain} />
        <label><input type="checkbox" bind:checked={row.enabled} />启用</label>
        <button class="ghost" on:click={() => removeRow(i)}>删除</button>
      </div>
    {/each}
    {#if discovered.length}
      <div class="muted small">
        扫描到：{discovered.map(d => d.name + (d.confReadable ? "" : "（conf 加密，需手填域名）")).join("、")}
      </div>
    {/if}
  </section>

  <section class="card">
    <div class="card-head"><strong>实时状态</strong></div>
    {#each liveTunnels as t}
      <div class="state-row">
        <span class="name">{t.name}</span>
        <span class="pill">{t.serviceState}</span>
        <span class="mono">{t.currentIP || "—"}</span>
        <span class="muted small">重连 {t.reconnectCount} 次 · {t.lastReconnectAt || "未重连"}</span>
        {#if t.lastError}<span class="err">{t.lastError}</span>{/if}
        <button on:click={() => reconnect(t.name)}>立即重连</button>
      </div>
    {:else}
      <div class="muted">暂无数据（启用并保存后开始监控）</div>
    {/each}
  </section>

  {#if err}<div class="err">{err}</div>{/if}
  <div class="actions">
    <button class="primary" on:click={save} disabled={busy}>{busy ? "保存中…" : "保存"}</button>
  </div>
</div>

<style>
  .page { max-width: 760px; }
  h2 { margin: 0 0 4px; }
  .muted { color: var(--text-dim); font-size: 13px; }
  .small { font-size: 12px; }
  .card { border: 1px solid var(--border); border-radius: 8px; padding: 14px 16px; margin: 14px 0; background: var(--bg-1); }
  .card-head { display: flex; justify-content: space-between; align-items: center; margin-bottom: 10px; }
  .grid { display: grid; grid-template-columns: 1fr 1fr; gap: 10px; margin-top: 10px; }
  .span2 { grid-column: span 2; }
  .row { display: flex; align-items: center; gap: 8px; font-size: 13px; }
  .tun-row { display: grid; grid-template-columns: 1.2fr 2fr auto auto; gap: 8px; align-items: center; margin: 6px 0; }
  .state-row { display: flex; align-items: center; gap: 12px; padding: 6px 0; font-size: 13px; flex-wrap: wrap; }
  .name { font-weight: 600; min-width: 80px; }
  .mono { font-family: var(--font-mono); }
  .pill { font-size: 11px; padding: 2px 8px; border-radius: 999px; border: 1px solid var(--border); }
  .err { color: var(--bad); font-size: 12.5px; }
  .actions { margin-top: 10px; }
  .primary { background: var(--accent); color: #fff; border-color: var(--accent); }
  .ghost { background: transparent; }
  input { background: var(--bg-2); border: 1px solid var(--border); border-radius: 4px; padding: 5px 8px; color: var(--text); }
  button { background: var(--bg-2); border: 1px solid var(--border); border-radius: 4px; padding: 5px 12px; cursor: pointer; color: var(--text); }
  button:disabled { opacity: 0.5; }
</style>
