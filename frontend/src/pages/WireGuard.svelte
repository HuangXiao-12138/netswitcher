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

  // `status` 是 App.svelte 推送的实时 StatusResponse（其 `wireguard` 字段携带
  // TunnelState[]）；配置草稿（enabled/poll/dns/tunnels 表单）由 load() 单独加载。
  export let status: StatusResponse | null = null;

  let discovered: DiscoveredTunnel[] = [];
  let busy = false;
  let scanning = false;
  let loaded = false; // 首屏加载完成（M7：未完成时显示 loading，避免空表单闪烁）
  let err = ""; // save / reconnect 错误（编辑时清，见 clearErrOnEdit / L4）
  let loadErr = ""; // load 错误，独立持有——load 会批量赋值字段触发 reactive，若共用 err 会被误清
  let saveMsg = ""; // save 成功提示（如"已保存，N 行被跳过"）——成功语义，用 warn 色区别于 err 红色（LOW-3）

  // 字段级校验错误（M6）：后端 ValidationErrors 解析成 path→msg，供输入框高亮。
  let fieldErrors: Record<string, string> = {};
  // reconnect 进行中的隧道名（LOW-2）：按钮在请求期间 disabled，防重复点击——ManualReconnect 秒级耗时。
  let reconnectingName: string | null = null;

  // 可编辑配置草稿（隧道名 + 域名列表）。
  let draft: { name: string; endpointDomain: string; enabled: boolean }[] = [];
  let enabled = false;
  let poll = 30;
  let cooldown = 60;
  let dns = "223.5.5.5,119.29.29.29";

  // 上次保存的配置快照——dirty 比对的基准。
  let savedCfg: WireGuardConfig | null = null;

  // liveTunnels 只取推送状态；后端 Poke / 轮询完会经 OnStateChange 推 fresh status，
  // 这里自动更新——所以 reconnect / save 后无需前端再主动拉状态（H1 / L3）。
  $: liveTunnels = status?.wireguard ?? [];
  // 按隧道名把实时状态索引，供 tun-card 内联显示。
  $: stateByName = new Map(liveTunnels.map((t) => [t.name, t]));
  // 陷阱提示：stFor() 只能用在 {#if}/{:else if} 的【条件表达式】里——那里它与 stateByName.get
  // 同处一个表达式，Svelte 会随 stateByName 重评估。但【绝不能】用于 {@const} 缓存：Svelte 的
  // 响应式是编译时静态分析，只追踪 @const 表达式里直接出现的响应式变量；stFor 是函数调用，
  // Svelte 不会分析函数体，于是 @const t 在 stateByName 更新后不重算，整条状态条（标签颜色/
  // IP/热更新次数/错误）会卡旧值，直到组件销毁重建（切走再切回）才恢复。下方 tun-card 的
  // @const t 因此直接索引 stateByName，绕开函数调用。
  function stFor(name: string): TunnelState {
    return stateByName.get(name)!;
  }

  // serviceState 汉化 + 颜色映射（M3）。
  const stateLabel: Record<string, string> = {
    running: "监控中", stopped: "已断开", missing: "未安装", disabled: "已禁用",
  };
  const stateTagClass: Record<string, string> = {
    running: "good", stopped: "warn", missing: "bad", disabled: "off",
  };

  // lastReconnectAt 是 RFC3339，格式化为本地时间（M4）。零值兜底：time.Time 零值序列化成
  // "0001-01-01T00:00:00Z"——new Date 能解析、isNaN 为 false，须再判年份 < 1970，否则从未
  // 热更新过的稳态隧道（reconnectCount=0，最常见场景）会显示 "1/1/1, 8:00:00 AM"。
  function fmtTime(s: string): string {
    if (!s) return "未热更新";
    const d = new Date(s);
    if (isNaN(d.getTime()) || d.getFullYear() < 1970) return "未热更新";
    return d.toLocaleString();
  }

  // 由表单构造 WireGuardConfig（save 用）。不完整行（缺 name 或 domain）被过滤——
  // 它们无法监控，发到后端只会触发 MissingField。save 会统计被跳过的行并提示（H2）。
  function buildCfg(): WireGuardConfig {
    return {
      enabled,
      pollIntervalSeconds: Number(poll) || 30,
      reconnectCooldownSeconds: Number(cooldown) || 60,
      dnsServers: dns.split(",").map((s) => s.trim()).filter(Boolean),
      tunnels: draft
        .filter((d) => d.name.trim() && d.endpointDomain.trim())
        .map((d) => ({ name: d.name.trim(), endpointDomain: d.endpointDomain.trim(), enabled: d.enabled })),
    };
  }

  // 草稿行签名（只含有内容的行，trim 后比较）——给 dirty 用。
  function rowsSig(rows: { name?: string; endpointDomain?: string; enabled?: boolean }[]): string {
    return JSON.stringify(
      rows
        .map((r) => ({
          name: (r.name ?? "").trim(),
          endpointDomain: (r.endpointDomain ?? "").trim(),
          enabled: r.enabled,
        }))
        .filter((r) => r.name || r.endpointDomain)
    );
  }

  // 响应式脏检查（M1）：用原始输入值比较，不经过 Number()||N 规范化——否则清空 poll
  // （"" → Number→0 → ||30 → 30）会被当作"没改"，cooldown=0 也被判等价于默认 60。
  // 字段必须在此直接出现（Svelte 不追踪函数体内的读取），字面量与 buildCfg 保持一致。
  $: dirty = savedCfg !== null && (
    enabled !== savedCfg.enabled ||
    String(poll ?? "") !== String(savedCfg.pollIntervalSeconds ?? "") ||
    String(cooldown ?? "") !== String(savedCfg.reconnectCooldownSeconds ?? "") ||
    dns !== (savedCfg.dnsServers ?? []).join(",") ||
    rowsSig(draft) !== rowsSig(savedCfg.tunnels ?? [])
  );

  // 编辑即清 save / reconnect 错误（L4）。逗号表达式前缀列出依赖以触发 Svelte 响应式追踪，
  // 末尾调用清错函数——依赖无需塞进函数签名，TS 也就不会报参数数量不匹配。
  $: enabled, poll, cooldown, dns, draft, clearErrOnEdit();
  function clearErrOnEdit() {
    if (err) err = "";
    if (Object.keys(fieldErrors).length) fieldErrors = {};
    if (saveMsg) saveMsg = "";
  }

  async function load() {
    loadErr = ""; err = ""; fieldErrors = {};
    try {
      const cfg = (await api.getConfig()) as Config;
      const wg = cfg.wireguard;
      enabled = !!wg?.enabled;
      poll = wg?.pollIntervalSeconds ?? 30;
      cooldown = wg?.reconnectCooldownSeconds ?? 60;
      dns = (wg?.dnsServers ?? ["223.5.5.5", "119.29.29.29"]).join(",");
      draft = (wg?.tunnels ?? []).map((t: any) => ({
        name: t.name ?? "",
        endpointDomain: t.endpointDomain ?? "",
        enabled: t.enabled ?? true,
      }));
      savedCfg = buildCfg(); // 初始化快照 → dirty 从 false 起
    } catch (e: any) {
      loadErr = e?.message ?? String(e);
    } finally {
      loaded = true;
    }
  }

  async function scan() {
    scanning = true; err = "";
    try {
      discovered = await api.scanTunnels();
      // 为未在草稿中的扫描隧道预填行（L1：循环内同步更新 have，避免 discovered 自身
      // 重复或与已有行同名时重复添加）。
      const have = new Set(draft.map((d) => d.name));
      const add: { name: string; endpointDomain: string; enabled: boolean }[] = [];
      for (const d of discovered) {
        if (!have.has(d.name)) {
          add.push({ name: d.name, endpointDomain: "", enabled: true });
          have.add(d.name);
        }
      }
      if (add.length) draft = [...draft, ...add];
    } catch (e: any) { err = e?.message ?? String(e); }
    finally { scanning = false; }
  }

  // 被跳过的不完整行数（有 name 或 domain 但不全）——H2：告知用户，不静默丢弃。
  function incompleteCount(): number {
    return draft.filter((d) => {
      const n = d.name.trim(), dom = d.endpointDomain.trim();
      return (n || dom) && !(n && dom);
    }).length;
  }

  async function save() {
    busy = true; err = ""; fieldErrors = {}; saveMsg = "";
    try {
      const skipped = incompleteCount();
      await api.saveWireGuardConfig(buildCfg());
      await load(); // 刷新 savedCfg → dirty=false（不完整行被后端过滤，load 后从草稿消失）
      if (skipped > 0) {
        saveMsg = `已保存。${skipped} 行因名称或域名未填完整被跳过（未发送）。`;
      }
    } catch (e: any) {
      parseErrors(e);
    } finally { busy = false; }
  }

  async function reconnect(name: string) {
    // H1：不调 load()——后端 Poke → 轮询 → OnStateChange 会推送 fresh status，
    // liveTunnels 自动更新；调 load() 会用后端配置重置 draft，丢失用户未保存的编辑。
    // LOW-2：reconnectingName 让按钮在请求期间 disabled，防止重复点击。
    err = "";
    reconnectingName = name;
    try { await api.reconnectTunnel(name); }
    catch (e: any) { err = e?.message ?? String(e); }
    finally { reconnectingName = null; }
  }

  // 解析后端 ValidationErrors（Error() 格式 "path: msg; path: msg"）成字段级（M6）。
  // 全局字段（poll/cooldown/dns）用于输入框高亮；完整错误仍在 err 区显示，含 path 可定位。
  function parseErrors(e: any) {
    const msg = e?.message ?? String(e);
    fieldErrors = {};
    for (const part of msg.split(/;\s*/)) {
      const m = part.match(/^\s*([\w.]+(?:\[\d+\])?(?:\.\w+)?)\s*:\s*(.+)$/);
      if (m) {
        const path = m[1].trim();
        if (!fieldErrors[path]) fieldErrors[path] = m[2].trim();
      }
    }
    err = msg;
  }

  function addRow() { draft = [...draft, { name: "", endpointDomain: "", enabled: true }]; }
  function removeRow(i: number) { draft = draft.filter((_, idx) => idx !== i); }

  onMount(load);
</script>

<div class="page">
  {#if !loaded}
    <div class="loading-box muted">加载中…</div>
  {:else}
    {#if loadErr}
      <div class="err banner">
        <span>⚠ {loadErr}</span>
        <button class="ghost small-btn" on:click={load}>重试加载</button>
      </div>
    {/if}

    <div class="head">
      <div>
        <h2>WireGuard DDNS 自动重连</h2>
        <div class="muted sub">监控隧道 Endpoint 域名的 IP，变化时自动热更新端点（wg set，零停机），DDNS 变更后无需手动重连。</div>
      </div>
    </div>

    {#if status?.wireguardError}
      <div class="wg-error-banner">⚠ {status.wireguardError}</div>
    {/if}

    <section class="card">
      <div class="adv-row">
        <div class="label">启用自动重连<small>wireguard.enabled</small></div>
        <div class="control">
          <span class="toggle">
            <span class="toggle-sw" class:off={!enabled}
              on:click={() => (enabled = !enabled)}
              on:keydown={(e) => { if (e.key === " " || e.key === "Enter") { e.preventDefault(); enabled = !enabled; } }}
              role="switch" tabindex="0" aria-checked={enabled} aria-label="启用自动重连"></span>
            <span class="toggle-label">{enabled ? "已启用" : "未启用"}</span>
          </span>
        </div>
      </div>
      <div class="adv-row">
        <div class="label">轮询间隔<small>pollIntervalSeconds</small></div>
        <div class="control">
          <input class="num" type="number" min="10" max="3600" bind:value={poll}
            class:invalid={!!fieldErrors["wireguard.pollIntervalSeconds"]} aria-label="轮询间隔（秒）" />
          <span class="mini">秒 · 取值 10–3600</span>
        </div>
      </div>
      {#if fieldErrors["wireguard.pollIntervalSeconds"]}
        <div class="row-err">{fieldErrors["wireguard.pollIntervalSeconds"]}</div>
      {/if}
      <div class="adv-row">
        <div class="label">重连冷却<small>reconnectCooldownSeconds</small></div>
        <div class="control">
          <input class="num" type="number" min="0" max="3600" bind:value={cooldown}
            class:invalid={!!fieldErrors["wireguard.reconnectCooldownSeconds"]} aria-label="重连冷却（秒）" />
          <span class="mini">秒 · 留空默认 60</span>
        </div>
      </div>
      {#if fieldErrors["wireguard.reconnectCooldownSeconds"]}
        <div class="row-err">{fieldErrors["wireguard.reconnectCooldownSeconds"]}</div>
      {/if}
      <div class="adv-row">
        <div class="label">DNS 服务器<small>dnsServers</small></div>
        <div class="control">
          <input class="dns" type="text" bind:value={dns}
            class:invalid={Object.keys(fieldErrors).some((k) => k.startsWith("wireguard.dnsServers"))} aria-label="DNS 服务器" />
          <span class="mini">逗号分隔</span>
        </div>
      </div>
      {#if fieldErrors["wireguard.dnsServers"]}
        <div class="row-err">{fieldErrors["wireguard.dnsServers"]}</div>
      {/if}
    </section>

    <section class="card">
      <div class="card-head">
        <strong>隧道</strong>
        <div class="head-btns">
          <button on:click={scan} disabled={scanning || busy}>{scanning ? "扫描中…" : "扫描隧道"}</button>
          <button on:click={addRow}>+ 新增</button>
        </div>
      </div>
      {#each draft as row, i}
        <div class="tun-card">
          <div class="tun-head">
            <input class="tun-name" placeholder="隧道名（例如 wg0）" bind:value={row.name} aria-label="隧道名" />
            <span class="toggle">
              <span class="toggle-sw" class:off={!row.enabled}
                on:click={() => (row.enabled = !row.enabled)}
                on:keydown={(e) => { if (e.key === " " || e.key === "Enter") { e.preventDefault(); row.enabled = !row.enabled; } }}
                role="switch" tabindex="0" aria-checked={row.enabled} aria-label="启用监控"></span>
              <span class="toggle-label">监控</span>
            </span>
            <button class="ghost" on:click={() => removeRow(i)}>删除</button>
          </div>
          <div class="tun-field">
            <span class="tun-field-label">Endpoint 域名<small>endpointDomain</small></span>
            <input placeholder="例如 home.example.com" bind:value={row.endpointDomain}
              class:error-missing={row.name.trim() && !row.endpointDomain.trim()}
              aria-label="Endpoint 域名" />
            {#if row.name.trim() && !row.endpointDomain.trim()}
              <span class="hint-domain">需填域名（否则即使启用也会跳过监控）</span>
            {/if}
          </div>
          {#if !enabled || !row.enabled}
            <div class="tun-status">
              <span class="tag off">已禁用</span>
              <span class="muted small">{!enabled ? "自动重连已关闭" : "该隧道监控已关闭"}</span>
            </div>
          {:else if row.name.trim() && stateByName.get(row.name.trim()) && stFor(row.name.trim()).serviceState !== "disabled"}
            {@const t = stateByName.get(row.name.trim())}
            {#if t}
              {@const cls = stateTagClass[t.serviceState] ?? ""}
              <div class="tun-status">
                <span class="tag {cls}">{stateLabel[t.serviceState] ?? t.serviceState}</span>
                <span class="mono">{#if t.currentIP}{t.currentIP}{:else}<span class="faint-dash">—</span>{/if}</span>
                <span class="muted small">热更新 {t.reconnectCount} 次 · {fmtTime(t.lastReconnectAt)}</span>
                {#if t.lastError}<span class="last-error">⚠ {t.lastError}</span>{/if}
                {#if t.serviceState === "running" && row.endpointDomain.trim()}
                  {@const recBusy = reconnectingName === row.name.trim()}
                  <span class="spacer"></span>
                  <!-- M2：dirty 时禁用——表单域名可能与已保存的不一致，先保存确保热更新用对配置。
                       LOW-2：recBusy 防止重连请求期间重复点击（ManualReconnect 秒级耗时）。 -->
                  <button on:click={() => reconnect(row.name.trim())} disabled={dirty || recBusy}
                    title={dirty ? "请先保存配置再热更新" : "立即热更新端点（绕过冷却，零停机）"}>{recBusy ? "更新中…" : "立即更新"}</button>
                {/if}
              </div>
            {/if}
          {:else if row.name.trim() && row.endpointDomain.trim()}
            <!-- 已配置但尚无实时状态：dirty=未保存（保存后开始监控）；!dirty=已保存、等待首次
                 轮询推送（M5：区分两种文案，避免已保存仍显示"保存后开始监控"）。 -->
            <div class="tun-status"><span class="muted small">{dirty ? "保存后开始监控" : "等待轮询…"}</span></div>
          {/if}
        </div>
      {:else}
        <div class="muted empty-hint">尚未添加隧道。点「扫描隧道」自动发现，或「+ 新增」手动填写。</div>
      {/each}
      {#if discovered.length}
        <div class="muted small scan-hint">
          扫描到：{discovered.map((d) => d.name + "（需手填域名）").join("、")}
        </div>
      {/if}
    </section>

    {#if err}<div class="err">{err}</div>{/if}
    {#if saveMsg}<div class="save-msg">{saveMsg}</div>{/if}
    <div class="actions">
      {#if dirty}<span class="unsaved-pip">有未保存的修改</span>{/if}
      <span class="spacer"></span>
      <button class="primary" on:click={save} disabled={!dirty || busy || scanning}>
        {busy ? "保存中…" : "保存"}
      </button>
    </div>
  {/if}
</div>

<style>
  /* 标题区（H3：与 Status / Settings / Routes 一致——.head 容器 + h2 18px + .muted 副标题）*/
  .head { margin-bottom: 14px; }
  h2 { margin: 0; font-size: 18px; }
  .sub { margin-top: 2px; }
  .muted { color: var(--text-dim); font-size: 13px; }
  .small { font-size: 12px; }
  .loading-box { padding: 24px; }
  .banner { display: flex; align-items: center; gap: 10px; margin-bottom: 12px; }
  .small-btn { padding: 4px 10px; font-size: 12px; }
  .row-err { color: var(--bad); font-size: 11.5px; margin: -4px 0 6px; }

  /* 卡片：外观复用全局 .card，仅微调内边距让 adv-row 分隔线贴齐 */
  .card { margin: 14px 0; padding: 2px 16px 12px; }
  .card-head { display: flex; justify-content: space-between; align-items: center; padding: 12px 0 4px; }
  .head-btns { display: flex; gap: 8px; }

  /* adv-row（对齐 Profiles）：横向 label:control + 主副标签 + 虚线分隔（L5）*/
  .adv-row { display: flex; align-items: center; gap: 14px; padding: 11px 0; border-bottom: 1px dashed var(--border-soft); }
  .adv-row:last-child { border-bottom: none; }
  .adv-row .label { width: 150px; font-size: 12.5px; color: var(--text-dim); flex-shrink: 0; }
  .adv-row .label small { display: block; font-size: 10.5px; color: var(--text-faint); font-family: var(--font-mono); margin-top: 1px; }
  .adv-row .control { flex: 1; display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
  .adv-row .num { width: 72px; font-family: var(--font-mono); }
  .adv-row .dns { flex: 1; min-width: 220px; }
  .mini { font-family: var(--font-mono); font-size: 11px; color: var(--text-faint); }

  /* toggle：视觉复用全局 .toggle-sw（:not(.off) 即绿色），此处仅容器布局 */
  .toggle { display: inline-flex; align-items: center; gap: 8px; }
  .toggle-label { font-size: 12px; color: var(--text-faint); }

  /* 隧道卡片 */
  .tun-card { border: 1px solid var(--border-soft); border-radius: var(--radius-sm); padding: 10px 12px; margin: 10px 0; background: var(--bg-2); }
  .tun-head { display: flex; align-items: center; gap: 10px; }
  .tun-name { flex: 0 1 170px; font-family: var(--font-mono); font-weight: 600; }
  .tun-head .toggle { margin-left: auto; }
  .tun-field { margin-top: 8px; }
  .tun-field-label { display: block; font-size: 12.5px; color: var(--text-dim); margin-bottom: 4px; }
  .tun-field-label small { font-family: var(--font-mono); font-size: 10.5px; color: var(--text-faint); margin-left: 4px; }
  .tun-field input { width: 100%; }
  .hint-domain { display: block; font-size: 11px; color: var(--warn); margin-top: 4px; }
  .empty-hint { padding: 8px 0; }
  .scan-hint { margin-top: 6px; }

  /* 隧道卡片内的状态条（配置与状态整合）*/
  .tun-status { display: flex; align-items: center; gap: 12px; padding-top: 9px; margin-top: 10px; font-size: 13px; flex-wrap: wrap; border-top: 1px dashed var(--border-soft); }
  .tun-status .spacer { flex: 1; }
  .mono { font-family: var(--font-mono); }
  .faint-dash { color: var(--text-faint); }
  .last-error { color: var(--bad); font-size: 12px; background: rgba(248,113,113,0.06); padding: 2px 8px; border-radius: 4px; }

  /* 操作区 / 错误 / 成功提示 */
  .err { color: var(--bad); font-size: 12.5px; }
  .save-msg { color: var(--warn); font-size: 12.5px; }
  .actions { display: flex; align-items: center; gap: 8px; padding-top: 16px; border-top: 1px solid var(--border-soft); margin: 16px 0 14px; }
  .actions .spacer { flex: 1; }

  /* 未保存标记（对齐 Profiles）*/
  .unsaved-pip { font-family: var(--font-mono); font-size: 11px; color: var(--warn); display: inline-flex; align-items: center; gap: 5px; }
  .unsaved-pip::before { content: '●'; font-size: 8px; }

  /* wg.exe 缺失横幅 */
  .wg-error-banner { background: rgba(250,204,21,0.08); border: 1px solid rgba(250,204,21,0.35); color: var(--warn); padding: 8px 12px; border-radius: 8px; font-size: 12px; margin: 10px 0; line-height: 1.5; }

  /* 域名缺失：输入框 warn 边框 */
  input.error-missing { border-color: var(--warn); }
  input.error-missing:focus { border-color: var(--warn); }
</style>
