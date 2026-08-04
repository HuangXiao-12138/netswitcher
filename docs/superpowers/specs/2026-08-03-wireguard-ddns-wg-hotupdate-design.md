# NetSwitcher WireGuard DDNS wg.exe 零停机热更新重构 — 设计规格

> 本文档是给实现者的设计 spec。技术决策已锁定，实现者不应擅自更换路线；如遇阻塞见第 11 章「风险与边界」。
>
> 本规格是对 [2026-08-03-wireguard-ddns-management-design.md](./2026-08-03-wireguard-ddns-management-design.md)（路线 A：sc 重启）的**演进**，实现该文 §12 预告的「路线 C 零断连」，但用 `wg.exe`（官方 CLI，随 WireGuard 安装）替代原计划的 `wgctrl`（其 Windows 后端有已知 bug，见 [WireGuard/wgctrl-go#146](https://github.com/WireGuard/wgctrl-go/issues/146)）。
>
> 日期：2026-08-03　状态：待审阅

---

## 1. 背景与演进动机

### 1.1 上一版做了什么

路线 A（已实现，分支 `feat/wireguard-ddns`，21 commit，三重验证通过）：定时用 miekg/dns 直查 DDNS 域名 IP → 与 `prevIP` 比对 → IP 变化时 `sc stop/start WireGuardTunnel$<name>` 冷重启隧道。WireGuard 服务重启时自行重新解析 `.conf` 里的 `Endpoint` 域名，拿到新 IP。

### 1.2 上一版的三个问题

1. **冷重启断连 ~30s**：`sc stop` → waitFor STOPPED（≤15s）→ `sc start` → waitFor RUNNING（≤15s）。期间隧道完全不可用。对「IP 变了要重连」这种高频场景，30s 断连体验差。
2. **STOPPED 隧道被强制重启**：watcher 的 `pollOnceWith` 只在 `ServiceMissing` 时跳过，**不跳过 `ServiceStopped`**。用户主动断开隧道后，watcher 下一 tick 会把它重新拉起——违背用户意图。
3. **配置字段在禁用时被锁死**：前端 `disabled={!enabled}`，未启用自动重连时连轮询/冷却/DNS 都改不了。

### 1.3 本期目标

把重连动作从「sc 冷重启」升级为「`wg set peer ... endpoint` 热更新」——**零停机**切到新 IP；顺带用 `wg show endpoints` 作为 IP 基准（替代自维护的 `prevIP`），解决重启 app 丢基准、STOPPED 误重启等问题；并修前端可用性（字段常可编辑 + 未保存提示 + 边界状态可视化）。

### 1.4 为何用 wg.exe 而非 wgctrl

| 方案 | 机制 | 依赖 | 风险 | 决策 |
|---|---|---|---|---|
| **wg.exe（官方 CLI）** | `exec.Command("wg.exe", ...)` 跑 `wg show` / `wg set` | 随 WireGuard 安装，零额外 Go 依赖 | 命令输出解析需真机验证 | ✅ **选定** |
| wgctrl | `wgctrl.ConfigureDevice(UpdateOnly)` 进程内调用 | 引入 `golang.zx2c4.com/wireguard/wgctrl`，Windows 后端 | Windows 后端已知 bug（#146） | ❌ 风险高 |
| 保留 sc 重启 | `sc stop/start` | 无 | 30s 断连 | ❌ 本期要消除的痛点 |

`wg.exe` 是 WireGuard 跨平台标准 CLI，wireguard-windows 安装包把它放在 `%ProgramFiles%\WireGuard\wg.exe`，语法与 Linux 版一致。NetSwitcher 是特权 GUI（单进程管理员），直接 exec `wg.exe` 即可，零额外依赖（符合 KISS / 不引新库原则）。

---

## 2. 非目标（YAGNI，本期不做）

- **不做 wg.exe 缺失时的 sc 降级**：硬依赖 `wg.exe`，缺失则功能不可用并明确报错（用户已决策）。理由：有 `WireGuardTunnel$` 服务几乎必装了 wg.exe；双路径会让 watcher 维护两套比较基准（wg endpoints vs prevIP），测试面翻倍，违背 KISS。
- **不支持端口变化的 DDNS 场景**：端口从 `wg show endpoints` 复用（假设 DDNS 只变 IP 不变端口，覆盖 99% 场景）。端口也变的场景需用户手动处理。
- **不支持多 peer 隧道的全量管理**：`wg show endpoints` 多 peer 时取首个 peer + Debug 警告日志。标准 DDNS 隧道单 peer。
- **不改 config 数据模型**：`WireGuardConfig` / `WGTunnel` 结构不变，已存配置向后兼容。
- **不引入前端单测框架**：前端验证继续靠 svelte-check + preview（与 Profiles 等现有页一致），不引入 vitest。
- **不做「服务挂了自动拉起」**：本期只管「IP 变 → 热更新端点」，不管「服务停止 → 拉起服务」。STOPPED 隧道跳过监控。

---

## 3. 技术决策（已锁定）

### 3.1 重连动作：`wg set` 热更新（零停机）

```
wg set <iface> peer <base64-pubkey> endpoint <newIP>:<port>
```

运行时修改 peer endpoint，WireGuard 立即向新 IP 发起握手，**不断开隧道**（旧连接自然老化）。`<iface>` 是 wg 接口名（如 `wg0`），`<pubkey>` 与 `<port>` 由 `wg show` 自动获取，`<newIP>` 由 NetSwitcher DNS 解析得到。

### 3.2 三要素自动获取（用户只填域名）

`wg show <iface> endpoints` 一条命令同时返回 **{公钥, 当前 IP, 端口}**：

```
<base64-pubkey>\t<curIP>:<port>
```

- **公钥**：直接用作 `wg set peer` 的参数
- **当前 IP**：作为「隧道实际连接 IP」基准（替代 prevIP）
- **端口**：`wg set endpoint` 时原样复用（DDNS 端口不变）

用户配置只需填 `endpointDomain`（与上一版一致），**无需填公钥/端口**。

### 3.3 基准换源：`wg show endpoints` 替代 `prevIP`

| 维度 | 旧基准（prevIP map） | 新基准（wg show curIP） |
|---|---|---|
| 来源 | app 内存，每 tick 解析后更新 | 隧道实际连接 IP（ground truth） |
| 重启 app | 丢失（首次 seed 不触发重连） | 不丢失（每 tick 从 wg 读） |
| 反映隧道真实状态 | 否（app 认为的 IP） | 是（隧道实际连的 IP） |
| 维护成本 | 需 prevIP map + 首次 seed 逻辑 + ManualReconnect 清 prevIP | 无（只读 wg） |

**删除 `prevIP` map 与「首次 seed 不重启」逻辑**——每 tick 都从 `wg show` 拿真实 curIP，与 DNS 解析的 newIP 比，不等则热更新。没有「首次」概念。

### 3.4 wg.exe 硬依赖 + 启动检测

core 装配 wguard 时检测 wg.exe：

1. `exec.LookPath("wg.exe")`（查 PATH）
2. 失败 → 查 `%ProgramFiles%\WireGuard\wg.exe`
3. 失败 → 查 `%ProgramFiles(x86)%\WireGuard\wg.exe`
4. 都失败 → **不启动 watcher**，`StatusResponse.WireGuardError` 填「未检测到 wg.exe，自动重连不可用，请安装官方 WireGuard」，UI 显示红色横幅

路径探测函数可注入（测试用假探测）。

### 3.5 接口名 / 服务名映射（沿用现有）

- 配置 `WGTunnel.Name`、`DiscoveredTunnel.Name`、wg 接口名：均为去前缀的 `wg0`（[discovery.go:46](../../../internal/wguard/discovery.go:46) 已 `TrimPrefix`）
- `sc` 命令用 `svc(name)` 加前缀 → `WireGuardTunnel$wg0`（[restarter.go:90](../../../internal/wguard/restarter.go:90) 现有 `svc()` 保留）
- `wg` 命令直接用 `name` → `wg0`

### 3.6 DNS 解析（不变）

沿用上一版的 `DNSResolver`（miekg/dns 直查 `dnsServers`，绕过本机 DNS 缓存，UDP→TCP 兜底）。本期不改动 resolver。

---

## 4. 架构与模块边界

### 4.1 组件关系（变更后）

```
core.Core
└── wguard
      ├── Discovery    扫 WireGuardTunnel$* 服务 → [{Name, ServiceRunning}]（UI 辅助 + tick 状态检测）
      ├── Resolver     DNS 查询（miekg/dns，不变）
      ├── TunnelController  ✨替代 Restarter
      │     ├── Status       sc query（保留，区分 running/stopped/missing）
      │     ├── Endpoints    wg show endpoints → {pubkey, curIP, port}
      │     └── SetEndpoint  wg set peer endpoint（零停机热更新）
      └── Watcher      周期 loop：配置主导 + Scan 辅助 → 逐隧道监控
```

### 4.2 关键设计决策

1. **`TunnelController` 替代 `Restarter`**：旧 `Restarter`（Status + Restart）语义不再准确（不再「restart」）。新接口三方法：`Status`（sc，保留）/ `Endpoints`（wg show，新）/ `SetEndpoint`（wg set，新）。仍可注入，测试用 fake。
2. **配置主导 + Scan 辅助**：tick 遍历**配置里的隧道**（用户意图），用 Scan 结果给每个隧道标 RUNNING/STOPPED/missing；Scan 发现但配置里没有的 RUNNING 隧道单独提示。既满足「动态发现」，又让用户填的每个隧道都有状态可见。
3. **基准只读 wg show**：删除 `prevIP` map，每 tick 从 `wg show endpoints` 读 curIP 作基准。
4. **锁结构沿用 I-1 修复**：`restartMu`（串行化 pollOnceWith + ManualReconnect，跨 Scan/Endpoints/Resolve/SetEndpoint 慢调用）+ `stateMu`（仅守 `lastReconn` / `states` 短临界区）。`States()` 只取 `stateMu`，微秒返回，不阻塞 core.applyOnce（spec §11 沿用上一版）。
5. **状态并入现有 status 事件链**：wguard 状态仍走 `core.StatusResponse`，前端订阅同一 `status:changed`。新增并列字段 `WireGuardError` 表达全局不可用原因。

### 4.3 生命周期（不变）

- `core.Start` 装 wguard watcher（wg.exe 检测通过才启动）。
- `core.Stop` 停 watcher；不主动断开/重连任何隧道。
- watcher 仅在 `config.wireguard.enabled == true` 且 wg.exe 可用时执行监控。

---

## 5. 接口与模型重构

### 5.1 `TunnelController` 接口（替代 `Restarter`）

```go
// Endpoint 是一个 peer 的当前端点（来自 wg show endpoints）。
type Endpoint struct {
    PublicKey string      // base64 公钥（wg set peer 参数）
    IP        netip.Addr  // 当前连接 IP（基准）
    Port      int         // 端口（wg set endpoint 复用）
}

// TunnelController 控制一条 WireGuard 隧道：查状态 + 读端点 + 热更新端点。
// 替代旧 Restarter（Status+Restart）。实现：WgExeController（生产）/ fake（测试）。
type TunnelController interface {
    // Status 走 sc query，返回 running/stopped/missing（沿用 ServiceRestarter.Status）。
    Status(name string) (ServiceState, error)
    // Endpoints 走 wg show <iface> endpoints，解析首个 peer 的 {公钥, IP, 端口}。
    // 多 peer 取首个 + Debug 警告；peer 未握手（(none)）/ wg 失败 → error。
    Endpoints(name string) (Endpoint, error)
    // SetEndpoint 走 wg set <iface> peer <pubkey> endpoint <ip>:<port>，零停机热更新。
    SetEndpoint(name, pubKey string, ip netip.Addr, port int) error
}
```

`ServiceState`（running/stopped/missing）沿用，不改。

### 5.2 `WgExeController` 实现类（替代 `ServiceRestarter`）

复用现有 `runner` 缝（`exec.Command` + `HideWindow` + GBK `decode`）：

- **`Status`**：从 [restarter.go:36](../../../internal/wguard/restarter.go:36) `ServiceRestarter.Status` 原样搬来（`sc query` + `isMissing` + RUNNING/STOPPED 判定），逻辑不变。
- **`Endpoints`**：
  1. `run("wg.exe", "show", name, "endpoints")`
  2. 解析输出首行：tab 分隔 → `<base64-pubkey>` + `<ip>:<port>`
  3. `net.SplitHostPort` 拆 IP/端口（仅 IPv4；IPv6 `[::1]:port` 由 SplitHostPort 兼容，但本期仅 IPv4 端点）
  4. 多行（多 peer）→ 取首行 + `log.Debug("multiple peers, using first", "iface", name, "peers", len(lines))`
  5. 首行含 `(none)`（peer 未握手）→ 返 error「peer 未握手，无端点」
  6. wg.exe 非零退出 / 输出空 → 返 error
- **`SetEndpoint`**：
  1. `endpoint := fmt.Sprintf("%s:%d", ip.String(), port)`
  2. `run("wg.exe", "set", name, "peer", pubKey, "endpoint", endpoint)`
  3. 非零退出 → 返 error（含 decode 后的 stderr）

### 5.3 wg.exe 路径探测（可注入）

```go
// wgExePath 返回 wg.exe 的完整路径，或""表示未找到。
type pathFinder func() string

func defaultWgExePath() string {
    if p, err := exec.LookPath("wg.exe"); err == nil { return p }
    for _, root := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)")} {
        if root == "" { continue }
        p := filepath.Join(root, "WireGuard", "wg.exe")
        if _, err := os.Stat(p); err == nil { return p }
    }
    return ""
}
```

core.New 用 `defaultWgExePath`；返回 `""` → 不装 watcher + 填 `WireGuardError`。测试注入返回固定路径或 `""` 的假 finder。

### 5.4 `DiscoveredTunnel` 简化

```go
// 旧：{Name, ServiceRunning, EndpointDomain, ConfReadable}
// 新：{Name, ServiceRunning}
type DiscoveredTunnel struct {
    Name           string `json:"name"`
    ServiceRunning bool   `json:"serviceRunning"`
}
```

`readEndpointDomain` / `endpointHost` / conf 读取逻辑全部删除（域名手填，运行时不读 conf）。`ServiceDiscovery.Scan` 简化为：`sc query` → `parseServiceEntries`（保留）→ `[{Name: TrimPrefix, ServiceRunning}]`。

### 5.5 `StatusResponse` 扩展

```go
type StatusResponse struct {
    ...                                  // 现有字段
    WireGuard      []wguard.TunnelState  `json:"wireguard,omitempty"`
    WireGuardError string                `json:"wireguardError,omitempty"` // ✨新：wg.exe 缺失等全局错误
}
```

- `core.applyOnce` / `Status` fallback：wg.exe 缺失时 `WireGuardError` 填原因，`WireGuard` 为 nil/空；正常时 `WireGuardError` 空，`WireGuard` 填 `States()`。
- `core` 增字段 `wgDisabledReason string`（装配时定，不变），`applyOnce` 把它抄进 `StatusResponse.WireGuardError`。

### 5.6 `TunnelState` 不变

```go
type TunnelState struct {
    Name            string      `json:"name"`
    Domain          string      `json:"domain"`
    ServiceState    ServiceState `json:"serviceState"`
    CurrentIP       string      `json:"currentIP"`       // 填 wg show 的 curIP
    LastReconnectAt time.Time   `json:"lastReconnectAt"`
    ReconnectCount  int         `json:"reconnectCount"`
    LastError       string      `json:"lastError,omitempty"` // DNS/冷却/wg 错误/无域名/断开/未安装 提示
}
```

前端按 `(ServiceState, Domain, LastError)` 推导显示（见 §7.3），后端不新增 `MonitorState` 枚举。

---

## 6. Watcher 状态机

### 6.1 字段（删 prevIP）

```go
type Watcher struct {
    cfg       func() *config.WireGuardConfig
    resolver  Resolver
    ctrl      TunnelController           // ✨替代 restarter
    discovery Discovery                   // ✨新增（tick 用 Scan）
    clock     func() time.Time
    log       *slog.Logger

    restartMu  sync.Mutex                // 串行化 pollOnceWith + ManualReconnect
    stateMu    sync.Mutex                // 守 lastReconn / states
    lastReconn map[string]time.Time      // 保留（冷却）
    states     map[string]TunnelState    // 保留（UI 快照）
    // prevIP 删除

    stop, stopped chan struct{}
}
```

### 6.2 tick 数据流（配置主导 + Scan 辅助）

```
tick():
  c = cfg()
  if c == nil || !c.Enabled: return

  discovered, err = discovery.Scan()        // 一次 sc query all
  if err != nil: log.Warn("scan failed", err); return   // 跳过本轮（safeTick 兜底 panic）
  dmap = { dt.Name: dt.ServiceRunning for dt in discovered }   // 名→是否运行

  configured = { t.Name: t for t in c.Tunnels where t.IsEnabled() }

  // 1. 配置里的隧道：监控或标记状态
  for name, t in configured:
      pollOnceWith(name, t.EndpointDomain, dmap, c.DnsServers, c.ReconnectCooldownSeconds)

  // 2. Scan 发现但未配置的 RUNNING 隧道：提示
  for dt in discovered where dt.ServiceRunning and dt.Name not in configured:
      setState(dt.Name, TunnelState{
          Name: dt.Name, Domain: "", ServiceState: ServiceRunning,
          LastError: "发现未配置隧道（无域名，跳过）",
      })
```

### 6.3 `pollOnceWith`（单隧道监控，持 restartMu）

```
pollOnceWith(name, domain, dmap, dnsServers, cooldownSec):
  restartMu.Lock(); defer restartMu.Unlock()

  st = TunnelState{Name: name, Domain: domain}

  // (a) 服务状态（从 dmap，不再单独调 Status）
  running, known = dmap[name]
  if !known:
      st.ServiceState = ServiceMissing
      st.LastError = "隧道服务未安装"
      setState(name, st); return
  if !running:
      st.ServiceState = ServiceStopped
      st.LastError = "已断开（跳过监控）"
      setState(name, st); return
  st.ServiceState = ServiceRunning

  // (b) 域名检查
  if domain == "":
      st.LastError = "无域名，跳过"
      setState(name, st); return

  // (c) 读隧道当前端点（基准）—— wg show，慢调用，在 restartMu 不在 stateMu
  ep, err = ctrl.Endpoints(name)
  if err != nil:
      st.LastError = "读取端点失败: " + err
      setState(name, st); return        // 不热更新，下 tick 重试
  st.CurrentIP = ep.IP.String()

  // (d) 解析域名 —— DNS，慢调用，在 restartMu 不在 stateMu
  newIP, rerr = resolver.Resolve(domain, dnsServers)
  if rerr != nil:
      st.LastError = "DNS 解析失败: " + rerr
      setState(name, st); return        // 不热更新，下 tick 重试

  // (e) 比较 + 冷却（stateMu 短临界区）
  if newIP == ep.IP:
      setState(name, st); return        // 无变化（CurrentIP 已填）
  now = clock()
  stateMu.Lock()
  if last, ok = lastReconn[name]; ok && now.Sub(last) < cooldownSec*Second:
      st.LastError = "冷却中，跳过本次重连"
      stateMu.Unlock(); setState(name, st); return
  stateMu.Unlock()

  // (f) 热更新 —— wg set，慢调用，在 restartMu 不在 stateMu
  if serr = ctrl.SetEndpoint(name, ep.PublicKey, newIP, ep.Port); serr != nil:
      st.LastError = "热更新失败: " + serr
      setState(name, st); return        // 不更新 lastReconn，下 tick（过冷却）重试

  // (g) 成功 bookkeeping（stateMu 短临界区）
  stateMu.Lock()
  cur = states[name]
  lastReconn[name] = now
  st.LastReconnectAt = now
  st.ReconnectCount = cur.ReconnectCount + 1
  st.CurrentIP = newIP.String()         // 反映新 IP
  st.LastError = ""
  states[name] = st
  stateMu.Unlock()
```

**关键点**：
- 服务状态从 `dmap`（Scan 结果）取，**不在 pollOnceWith 内单独调 Status**（Scan 已含 RUNNING/STOPPED，避免每隧道再 sc query）。STOPPED / missing 直接标记并 return，**不调 Endpoints/Resolve/SetEndpoint** → 解决「STOPPED 被强制重启」。
- 基准是 `ep.IP`（wg show 的 curIP），无 prevIP、无首次 seed。
- SetEndpoint 失败不更新 `lastReconn`，下 tick（wg show 仍旧 IP、DNS 仍新 IP）会再检测到差异；冷却防止 flap 风暴。

### 6.4 `ManualReconnect`（手动热更新）

```
ManualReconnect(name):
  restartMu.Lock(); defer restartMu.Unlock()

  // 查配置拿 domain
  c = cfg(); domain = lookupDomain(c, name)
  if domain == "": return error("未配置域名，无法重连")

  // 服务必须 RUNNING
  svcState, _ = ctrl.Status(name)        // ManualReconnect 不走 Scan，单查
  if svcState != ServiceRunning: return error("隧道未运行，无法热更新")

  ep, err = ctrl.Endpoints(name); if err != nil: return err
  newIP, err = resolver.Resolve(domain, c.DnsServers); if err != nil: return err
  if err = ctrl.SetEndpoint(name, ep.PublicKey, newIP, ep.Port); err != nil: return err

  now = clock()
  stateMu.Lock()
  cur = states[name]
  lastReconn[name] = now
  states[name] = TunnelState{
      Name: name, Domain: domain, ServiceState: ServiceRunning,
      CurrentIP: newIP.String(), LastReconnectAt: now,
      ReconnectCount: cur.ReconnectCount + 1, LastError: "",
  }
  stateMu.Unlock()
  return nil
```

**语义变化**：旧 ManualReconnect = sc 完整 stop+start（重新握手）；新 = 手动触发热更新（Resolve + SetEndpoint），忽略冷却。**不再支持「完全断开重连」**——DDNS 场景不需要；隧道卡死时用户用 WireGuard 自带 UI 重启（文档说明，§7.5）。

### 6.5 `States()`、`setState`、`getState`、`safeTick`（不变）

沿用上一版 I-1 修复后的实现：`States()` 只取 `stateMu`；`safeTick` 包 `tick` 带 panic recover。

---

## 7. UI 集成（前端重构）

### 7.1 配置区（竖排 + 字段常可编辑）

- `enabled` 复选框（总开关）
- `轮询间隔(秒)` / `重连冷却(秒)` / `DNS 服务器(逗号分隔)`：**各占一行**（label + input 竖排），删除旧 `.grid` / `.span2`
- **移除所有 `disabled={!enabled}`**（字段始终可编辑）
- tunnels 行：name + domain + enabled + 删除（不变）

### 7.2 dirty 保存提示（复刻 [Profiles.svelte:84-108](../../../frontend/src/pages/Profiles.svelte:84)）

```ts
let savedSnapshot: FormState | null = null;   // load 后存原始 draft 形态快照

// formState = { enabled, poll, cooldown, dns, tunnels: [{name,domain,enabled}] }
$: dirty = savedSnapshot
  ? JSON.stringify(norm(formState)) !== JSON.stringify(norm(savedSnapshot))
  : false;
```

- `norm()`：`Number()` 归一 poll/cooldown、`dns` trim 后按逗号 split+trim+filter(Boolean) 再 join、`tunnels` 过滤空 name 行、`enabled` 三态归一为 bool。两侧同 norm 避免假阳性（Profiles 同款 bug）。
- 「有未保存的修改」pip（`.unsaved-pip`，复用 Profiles 样式类）
- 保存按钮 `disabled={!dirty || busy}`（干净时禁用）
- `save()` 成功 → `savedSnapshot = 深拷贝(formState)` 重置 dirty

### 7.3 状态区：边界状态推导显示

每隧道一行，按 `(ServiceState, Domain, LastError)` 推导文本 + 颜色：

| ServiceState | Domain | LastError | 显示 | 色 |
|---|---|---|---|---|
| `missing` | * | * | 未安装（配置填了名但系统没这个隧道） | 🔴 红 |
| `stopped` | * | * | 已断开（跳过监控） | ⚪ 灰 |
| `running` | 空 | * | 无域名，跳过 | 🟡 黄 |
| `running` | 有 | 含「冷却中」 | 冷却中，跳过本次 | 🟡 黄 |
| `running` | 有 | 含「DNS / 端点 / 热更新失败」 | 错误文本 | 🔴 红 |
| `running` | 有 | 空 | 监控中 · IP=`curIP` · 重连 N 次 | 🟢 绿 |
| ——（Scan 发现未配置的 RUNNING） | | | 发现隧道 `X`，未配置域名（跳过） | 🟡 黄 |

后端不新增枚举字段，纯前端推导（KISS）。颜色用现有 CSS 变量（`--bad` / `--text-dim` / `--warn` / `--good`，缺则补）。

### 7.4 wg.exe 缺失全局横幅

`status?.wireguardError` 非空 → 配置区顶部红色横幅：

> ⚠ 未检测到 wg.exe，自动重连不可用，请安装官方 WireGuard。

配置区仍可编辑并保存（装好 wg.exe 后重启 app 生效）。状态区隐藏（无数据）。

### 7.5 discovered / 扫描按钮

- `DiscoveredTunnel` 简化为 `{name, serviceRunning}`（删 `endpointDomain` / `confReadable`）
- 扫描按钮：发现的隧道名预填到 draft（`name` 填、`domain` 留空让用户补）；已在 draft 的不重复加
- 扫描结果提示行简化：「扫描到：wg0、wg1」（无 conf 加密提示，因字段已删）

### 7.6 文档（USER-MANUAL §14 + README）

- **§14.1**：域名手填（不变）；说明「扫描自动发现隧道名，补域名即可」
- **§14.2**：状态区新状态（监控中 / 断开 / 未安装 / 无域名 / 冷却 / 错误 / 未配置提示）
- **§14.3**：手动重连 = 热更新（零停机；不再完整重启；隧道卡死用 WireGuard 自带 UI 重启）
- **§14.4（限制）**：wg.exe 硬依赖（缺失报错）；端口从 endpoints 复用（DDNS 端口不变，端口变化不支持）；多 peer 取首个
- **§14.5**：真机验证清单（改 A 记录触发热更新，观察 0 停机；wg.exe 缺失横幅；STOPPED 跳过）
- **README**：WireGuard DDNS 特性行改「零停机热更新（wg set），无需重连」

---

## 8. 错误处理

| 场景 | 行为 |
|---|---|
| wg.exe 缺失 | 启动检测 → watcher 不启动 + `WireGuardError` 横幅 |
| `wg show` 解析异常 / `(none)` / 输出空 | Endpoints 返 error → `LastError`，不 SetEndpoint，下 tick 重试 |
| `wg set` 失败 | `LastError="热更新失败: ..."`，不更新 `lastReconn`，下 tick（过冷却）重试 |
| DNS 解析全失败 | `LastError="DNS 解析失败: ..."`，不 SetEndpoint，下 tick 重试 |
| 多 peer 隧道 | Endpoints 取首个 + `log.Debug` 警告，不报错 |
| Scan 失败（sc query 错误） | `log.Warn` + 跳过本轮 tick（safeTick 兜底 panic） |
| 配置隧道 STOPPED | 标「已断开（跳过监控）」，不调 wg，return |
| 配置隧道 missing | 标「未安装」，return |
| 配置隧道无 domain | 标「无域名，跳过」，return |
| 冷却期内 IP 再变 | `LastError="冷却中，跳过本次重连"`，不 SetEndpoint |
| watcher tick panic | safeTick `recover`，记 error，下 tick 继续 |
| ManualReconnect 时隧道未运行 | 返 error「隧道未运行，无法热更新」 |
| ManualReconnect 时无域名 | 返 error「未配置域名，无法重连」 |

**幂等**：SetEndpoint 多次设同一 endpoint 结果一致；状态查询只读。

---

## 9. 测试策略

### 9.1 后端单测（TDD，目标 80%+，全 mock 注入）

**`WgExeController`**（fake `runner` 注入，不依赖真 wg.exe）：
- `Status`：从 ServiceRestarter 测试搬来（sc query + isMissing + RUNNING/STOPPED）
- `Endpoints`：
  - 正常 IPv4 输出 `\t1.2.3.4:51820` → `{pubkey, 1.2.3.4, 51820}`
  - `(none)` → error
  - 多 peer 多行 → 取首个
  - wg.exe 非零退出 / 空输出 → error
- `SetEndpoint`：fake runner 捕获 `wg set <iface> peer <pub> endpoint <ip>:<port>` 参数逐字正确；非零退出 → error
- wg.exe 路径探测：注入假 `pathFinder`（返回固定路径 / `""`），测 LookPath + 常见目录 fallback

**`Watcher`**（fake `TunnelController` + fake `Discovery` + fake `Resolver` + 假时钟）：
- 配置隧道 RUNNING + IP 变 → SetEndpoint 调用 + ReconnectCount+1
- 配置隧道 RUNNING + IP 不变 → 不调 SetEndpoint
- STOPPED → 标断开，不调 Endpoints/Resolve/SetEndpoint
- missing → 标未安装
- 无 domain → 标跳过
- Scan 发现未配置 RUNNING → 标提示
- 冷却中 IP 变 → 不 SetEndpoint，标冷却
- DNS 失败 → 标 error，不 SetEndpoint
- Endpoints 失败 → 标 error，不 SetEndpoint
- SetEndpoint 失败 → 标 error，ReconnectCount 不增，下 tick 重试
- 多隧道互不干扰（两隧道独立 lastReconn/states）
- 锁：`TestStates_NotBlockedByRestart` 移植（Restart 换成 SetEndpoint，channel 同款确定性证明 States() 微秒返回）
- ManualReconnect：手动热更新 + 忽略冷却 + ReconnectCount+1；隧道未运行返 error；无 domain 返 error
- safeTick panic 恢复（保留）

**`Discovery`**：Scan 返回 `{Name, ServiceRunning}`；parseServiceEntries 保留（WG 前缀过滤 + STATE 归属）；删 readEndpointDomain / endpointHost 测试。

**`core` 装配**：
- wg.exe 存在 → watcher 启动 + `WireGuardError` 空 + `StatusResponse.WireGuard` 填 States
- wg.exe 缺失（假 finder 返 `""`）→ watcher nil + `WireGuardError` 填提示 + `StatusResponse.WireGuard` 空

### 9.2 前端验证（无 vitest）

- `svelte-check` 通过（零新增 error/warning，基线 15e/18w 不增）
- dirty / norm 抽成 `wireguard-form.ts` 纯函数（svelte-check 类型保证 + preview 手动验证 dirty 翻转、保存后重置）
- preview 端到端：配置竖排、字段常可编辑、未保存 pip、保存按钮禁用逻辑、状态区边界状态显示、wg.exe 缺失横幅（注入假 status 验证）

### 9.3 回归

- `go test -race ./...` 现有用例全绿（wguard 重写后测试更新，不影响 netwatch/routeengine/nrpt）
- `npm run build` 成功

### 9.4 集成（真机/VM，§7.5 清单文档化）

装官方 WireGuard + 可控 DDNS 隧道，改 A 记录，观察 ≤ `pollInterval` 内热更新、隧道零停机；验证冷却、STOPPED 跳过、wg.exe 缺失横幅。**不在自动化环境伪造结果**。

---

## 10. 迁移与分支策略

### 10.1 在 `feat/wireguard-ddns` 分支继续叠加

现有 21 commit（路线 A sc）已三重验证。本期在其上叠加 wg.exe 重构 commit，**不另开分支**：config / discovery / resolver / DNS / UI 骨架大量复用，wg.exe 是演进不是推翻。最终一起合并 master。

### 10.2 删除 / 重命名映射

| 旧（路线 A） | 新（wg.exe） |
|---|---|
| `Restarter` interface | 删 → `TunnelController` |
| `ServiceRestarter`（sc stop/start） | 删 → `WgExeController`（wg show/set + sc query Status） |
| `Restart(name)` 方法 | 删 → `SetEndpoint(name, pub, ip, port)` |
| `prevIP` map + 首次 seed 逻辑 | **删**（基准改 wg show endpoints） |
| tick 遍历 `c.Tunnels` + 单隧道 `Status` | 配置主导 + Scan 一次 + dmap 查状态 |
| ManualReconnect = sc restart | 手动热更新（Resolve + SetEndpoint） |
| `readEndpointDomain` / `endpointHost` | **删**（域名手填） |
| `DiscoveredTunnel.{EndpointDomain,ConfReadable}` | 删 → `{Name, ServiceRunning}` |
| `StatusResponse` 仅 `WireGuard []TunnelState` | 加并列 `WireGuardError string` |
| `core.Options.WgRestarter` | 改名 `WgController TunnelController` |
| `core.Options.WgDiscovery` | 保留（装配进 watcher，tick 用） |

### 10.3 config 向后兼容

`WireGuardConfig` / `WGTunnel` 结构不变；已存 `config.json` 的 `wireguard` 段直接可用。`applyDefaults` / `validateWireGuard` 不改。

### 10.4 测试重写

旧 watcher 测试（`TestAutoRetry_AfterRestartFailure` / `TestManualReconnect_ClearsPrevIP_NoRedundantRestart` / 首观察 seed / RestartFailure 等）随状态机语义变化**整体重写**。保留并移植：`TestStates_NotBlockedByRestart`（Restart→SetEndpoint）、`TestSafeTick_RecoversFromPanic`。restarter_test 的 Status 部分搬进 `WgExeController` 测试，Restart 部分删。

---

## 11. 风险与边界

| 风险 | 缓解 |
|---|---|
| **wg.exe 命令确切输出/参数格式需真机验证** | 单测全用 fake runner（不依赖真 wg.exe）；§7.5 真机清单兜底；解析逻辑保守（tab 分隔 + `net.SplitHostPort`），异常输出返 error 不崩溃 |
| wg.exe 不在 PATH 也不在常见目录 | 三级探测（LookPath → ProgramFiles → ProgramFiles(x86)）；缺失明确报错 + UI 横幅，不静默失效 |
| 端口复用假设不成立（DDNS 端口也变） | 本期不支持，文档明示；用户可手动改 .conf 重启隧道 |
| 多 peer 隧道取首个可能不是用户想监控的 | Debug 警告日志；标准 DDNS 单 peer；多 peer 场景文档标注不支持 |
| SetEndpoint 失败后下 tick 反复重试 | 冷却（默认 60s）防 flap 风暴；失败不更新 lastReconn，过冷却才再试 |
| 删除 prevIP 改用 wg show，若 wg show 异常 | Endpoints 失败 → LastError + 跳过，不热更新；基准临时不可用但不误操作 |
| watcher 拖累 core | 沿用 I-1 锁结构：慢调用在 restartMu，States() 只取 stateMu 微秒返回，不阻塞 applyOnce |
| wireguard-windows 的 wg.exe 行为与 Linux 版细微差异 | 真机验证（§7.5）；保守解析；wg.exe 是跨平台标准 CLI，差异预期极小 |
| STOPPED 隧道被 Scan 漏标 | Scan 的 parseServiceEntries 已验证 RUNNING 归属正确（上一版 Task 6）；STOPPED 不在 dmap 的 running 集合 → pollOnceWith 走 !running 分支标断开 |

---

## 12. 实现阶段（高层，writing-plans 阶段细化）

每阶段一次或多次提交，严格顺序。TDD（先写失败测试）。

1. **接口与类型**：`TunnelController` / `Endpoint` / `pathFinder`；`DiscoveredTunnel` 瘦身；删 `Restarter` / `prevIP` 相关类型。编译通过（旧测试此时会断，预期）。
2. **`WgExeController` 实现 + 单测**：Status（搬）/ Endpoints（新，TDD）/ SetEndpoint（新，TDD）/ 路径探测（TDD）。
3. **`Discovery` 简化 + 单测更新**：删 readEndpointDomain/endpointHost；Scan 返回 `{Name, ServiceRunning}`。
4. **`Watcher` 状态机重写 + 单测**：配置主导 + Scan 辅助 + dmap；pollOnceWith 新流程；ManualReconnect 热更新语义；删 prevIP；锁结构沿用；移植 TestStates_NotBlockedByRestart + safeTick 测试。
5. **`core` 装配**：wg.exe 探测 → 装或不装 watcher；`WireGuardError` 字段；`Options.WgController` / `WgDiscovery`；StatusResponse 扩展。
6. **appapi + Wails 绑定**：`DiscoveredTunnel` 新形态同步 `models.ts`；`StatusResponse.wireguardError` 同步；4 方法签名不变（但返回类型变）。
7. **前端**：WireGuard.svelte 重构（竖排 + 移除 disabled + dirty 保存提示 + 边界状态推导 + 缺失横幅）；`wireguard-form.ts`（norm/dirty 纯函数）。
8. **文档**：USER-MANUAL §14 改写；README 特性行更新。
9. **回归**：`go test -race ./...` + `npm run check` + `npm run build` 全绿。

---

**规格结束。** 审阅通过后转入 writing-plans 产出可执行实现计划。
