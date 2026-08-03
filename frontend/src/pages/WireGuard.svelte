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

  // Snapshot of last saved config — used for dirty comparison.
  let savedCfg: WireGuardConfig | null = null;

  $: liveTunnels = status?.wireguard ?? tunnels;

  // Build a WireGuardConfig from the current form state. Shared by save()
  // and the dirty reactive comparison — no separate norm() needed because
  // buildCfg already normalises dns (split/trim/filter) and filters empty tunnels.
  function buildCfg(): WireGuardConfig {
    return {
      enabled,
      pollIntervalSeconds: Number(poll) || 30,
      reconnectCooldownSeconds: Number(cooldown) || 60,
      dnsServers: dns.split(",").map((s) => s.trim()).filter(Boolean),
      tunnels: draft
        .filter((d) => d.name && d.endpointDomain)
        .map((d) => ({ name: d.name, endpointDomain: d.endpointDomain, enabled: d.enabled })),
    };
  }

  // Deep-compare current form state against last saved snapshot.
  $: dirty = savedCfg !== null && JSON.stringify(buildCfg()) !== JSON.stringify(savedCfg);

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
      // Initialise saved snapshot so dirty starts as false after load.
      savedCfg = buildCfg();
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
          draft = [...draft, { name: d.name, endpointDomain: "", enabled: true }];
        }
      }
    } catch (e: any) { err = e?.message ?? String(e); }
    finally { scanning = false; }
  }

  async function save() {
    busy = true; err = "";
    try {
      await api.saveWireGuardConfig(buildCfg());
      await load(); // load() refreshes savedCfg → dirty = false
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
  <p class="muted">监控隧道 Endpoint 域名的 IP，变化时自动热更新端点（wg set，零停机），免去 DDNS 变更后手动重连。</p>

  {#if status?.wireguardError}
    <div class="wg-error-banner">⚠ {status.wireguardError}</div>
  {/if}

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
        <input placeholder="域名 home.example.com" bind:value={row.endpointDomain} class:error-missing={!row.endpointDomain && row.name} />
        <label><input type="checkbox" bind:checked={row.enabled} />启用</label>
        <button class="ghost" on:click={() => removeRow(i)}>删除</button>
        {#if row.name && !row.endpointDomain}
          <span class="hint-domain">需填域名</span>
        {/if}
      </div>
    {/each}
    {#if discovered.length}
      <div class="muted small">
        扫描到：{discovered.map(d => d.name + "（需手填域名）").join("、")}
      </div>
    {/if}
  </section>

  <section class="card">
    <div class="card-head"><strong>实时状态</strong></div>
    {#each liveTunnels as t}
      <div class="state-row">
        <span class="name">{t.name}</span>
        <span class="pill" class:pill-running={t.serviceState === "running"} class:pill-stopped={t.serviceState === "stopped"} class:pill-missing={t.serviceState === "missing"}>{t.serviceState}</span>
        <span class="mono">{#if t.currentIP}{t.currentIP}{:else}<span class="faint-dash">—</span>{/if}</span>
        <span class="muted small">重连 {t.reconnectCount} 次 · {t.lastReconnectAt || "未重连"}</span>
        {#if t.lastError}<span class="last-error">⚠ {t.lastError}</span>{/if}
        <button on:click={() => reconnect(t.name)}>立即更新</button>
      </div>
    {:else}
      <div class="muted">暂无数据（启用并保存后开始监控）</div>
    {/each}
  </section>

  {#if err}<div class="err">{err}</div>{/if}
  <div class="actions">
    {#if dirty}<span class="unsaved-pip">有未保存的修改</span>{/if}
    <button class="primary" on:click={save} disabled={!dirty || busy}>{busy ? "保存中…" : "保存"}</button>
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
  .pill-running { border-color: var(--good); color: var(--good); }
  .pill-stopped { border-color: var(--text-faint); color: var(--text-faint); }
  .pill-missing { border-color: var(--bad); color: var(--bad); }
  .faint-dash { color: var(--text-faint); }
  .last-error { color: var(--bad); font-size: 12px; background: rgba(248,113,113,0.06); padding: 2px 8px; border-radius: 4px; }
  .err { color: var(--bad); font-size: 12.5px; }
  .actions { margin-top: 10px; display: flex; align-items: center; gap: 8px; }
  .primary { background: var(--accent); color: #fff; border-color: var(--accent); }
  .ghost { background: transparent; }
  input { background: var(--bg-2); border: 1px solid var(--border); border-radius: 4px; padding: 5px 8px; color: var(--text); }
  input.error-missing { border-color: var(--warn); }
  button { background: var(--bg-2); border: 1px solid var(--border); border-radius: 4px; padding: 5px 12px; cursor: pointer; color: var(--text); }
  button:disabled { opacity: 0.5; }

  /* Unsaved-pip: matches Profiles.svelte .unsaved-pip */
  .unsaved-pip { font-family: var(--font-mono); font-size: 11px; color: var(--warn); display: inline-flex; align-items: center; gap: 5px; }
  .unsaved-pip::before { content: '●'; font-size: 8px; }

  /* wg.exe missing banner: adapted from Profiles.svelte .readonly-banner */
  .wg-error-banner { background: rgba(250,204,21,0.08); border: 1px solid rgba(250,204,21,0.35); color: var(--warn); padding: 8px 12px; border-radius: 8px; font-size: 12px; margin: 10px 0; line-height: 1.5; }

  /* Draft row domain hint */
  .hint-domain { font-size: 11px; color: var(--warn); grid-column: 1 / -1; }
</style>
