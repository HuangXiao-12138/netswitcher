# NetSwitcher WireGuard DDNS 自动重连 — 设计规格

> 本文档是给实现者的设计 spec。技术决策已锁定，实现者不应擅自更换路线；如遇阻塞见第 11 章「风险与边界」。
>
> 日期：2026-08-03　状态：待审阅

---

## 1. 背景与目标

### 1.1 要解决的痛点

WireGuard 客户端**只在隧道建立时解析一次 `Endpoint = 域名:端口`**，之后绝不重新解析。当该域名是 DDNS、其指向的 IP 发生变更时，客户端持有的 endpoint IP 失效，隧道断开，且不会自愈——用户必须**手动断开重连**，让它重新解析域名。

这是 WireGuard 公认的设计限制（`PersistentKeepalive` 也只能维持 NAT 映射，不能触发重新解析）。

### 1.2 目标

在 NetSwitcher 内新增一个常驻子系统，**自动监控用户 WireGuard 隧道 Endpoint 域名的 IP 变化，IP 一变就自动重启对应隧道服务**（等价于手动断开重连），让用户彻底摆脱手动重连。

### 1.3 与 NetSwitcher 现有能力的关系

本功能与 NetSwitcher 现有的「netwatch 网络变化 → debounce → 重下发路由」是**同一个「轮询 → 去抖 → 声明式 reconcile」模式**的又一次应用。新增子系统 `internal/wguard` 的定位与现有 `netwatch` / `nrpt` 完全对称，最大化复用现有架构资产。

---

## 2. 非目标（YAGNI，第一版不做）

- **不做 WireGuard 客户端**：不嵌入 wireguard-go、不分发 wintun.dll、不接管隧道协议栈。继续复用用户已安装的官方 WireGuard for Windows。
- **不做完整隧道管理器**：不导入/编辑 `.conf`、不生成密钥对、不做流量/握手统计、不管理多隧道生命周期（这些与官方客户端功能重叠）。
- **不做零断连热更新**：不在运行中改 peer endpoint（见第 12 章未来路径）。第一版通过重启隧道服务重连，接受秒级断连。
- **不碰服务端**：仅客户端侧，不管理 WireGuard server。
- **不做跨平台**：仅 Windows 10/11 x64（与 NetSwitcher 一致）。

---

## 3. 调研结论与技术决策（已锁定）

### 3.1 技术路线：路线 A —— 监控域名 + 重启隧道服务

候选过的三条路线：

| 路线 | 机制 | 断连 | 工作量/风险 | 决策 |
|---|---|---|---|---|
| **A. 监控域名 + 重启隧道服务** | 定时解析域名，IP 变了重启 `WireGuardTunnel$<名>` | 秒级 | 小 / 低 | ✅ **选定** |
| B. 嵌入 wireguard-go 自当客户端 | 进程内跑 WG，自己热更新 endpoint | 零 | 极大 / 高 | ❌ 重写客户端，偏离定位 |
| C. wgctrl 热更新 endpoint | `ConfigureDevice(UpdateOnly)` 运行时 set endpoint | 零 | 中 / 中（wgctrl Windows 后端有已知 bug） | ❌ 留作未来升级 |

**选 A 的理由**：精准命中痛点；完美复用现有架构；低风险快交付。**重连动作抽象成接口**（第 6.3 节），未来切到路线 C 调用方零改动。

### 3.2 客户端：官方 WireGuard for Windows

隧道以 `WireGuardTunnel$<name>` Windows 服务形式运行，`<name>` 即 conf 文件名（不含扩展名）。

### 3.3 域名类型：公网 DDNS

Endpoint 域名在公网可解析。

### 3.4 DNS 解析：直查公共 DNS，绕过本机缓存

**不用本机系统 DNS**（`net.LookupHost`）。三个坑：

1. **本机 DNS 缓存**：Windows `dnscache` 服务会缓存解析结果 → 拿到旧 IP，检测不到变化，功能直接失效。
2. **隧道接管 DNS**：WireGuard `.conf` 的 `DNS =` 字段会改写本机解析链，隧道连/断时行为不一致（鸡生蛋）。
3. **NRPT 自污染**：NetSwitcher 自己就在管 NRPT 规则，本机 DNS 行为会被自己配的规则影响。

**决策**：用 [`github.com/miekg/dns`](https://github.com/miekg/dns) 直接向「可配置的 DNS 服务器列表」发 A 记录查询，完全绕过本机 resolver 与缓存；多 DNS 容错（任一成功即用）。默认 DNS 服务器：`223.5.5.5`、`119.29.29.29`（国内公共 DNS；用户可改）。

---

## 4. 整体架构与模块边界

### 4.1 组件关系

```
core.Core（现有编排者，serialize 所有 apply）
├── netwatch       网络变化 → debounce → 重下发路由              （现有）
├── nrpt           域名 → DNS 服务器策略                          （现有）
└── wguard  ✨NEW   Endpoint 域名 IP 变化 → 重启隧道服务（冷却防抖）
      ├── Discovery   扫 WireGuardTunnel$* 服务；尽力读 .conf 提取域名（UI 辅助）
      ├── Resolver    DNS 查询（miekg/dns 直查公共 DNS，绕过本机缓存）  ← 接口
      ├── Restarter   重启隧道服务（sc stop/start WireGuardTunnel$<名>）← 接口
      └── Watcher     周期 loop：读 config.tunnels → 逐域名 Resolver → diff → 冷却判定 → Restarter
```

### 4.2 关键设计决策

1. **三个可注入接口**（学 [internal/nrpt](../../internal/nrpt/nrpt.go) 的 `Setter` 做法）：`Resolver` / `Restarter` / `Discovery`。生产实现走系统，测试注入 mock。核心逻辑（diff、冷却、重试）可纯单测。
2. **`Restarter` 是接口**——现实现 `ServiceRestarter`（重启服务），未来升级到路线 C 仅需新增 `WgctrlRestarter` 实现并替换，**调用方零改动**。
3. **防抖靠 `reconnectCooldownSeconds` + 「成功才更新 prevIP」**——DNS 监控是**定时轮询**（不像 netwatch 是事件驱动会在 1s 内抖动多次），单次 tick 内每域名只解析一次，本身不抖动，**故不需要 Debouncer**，比 netwatch 更简单。并发的「手动重连 + 自动重连」靠 `sync.Mutex` 把 Restart 串行化。
4. **状态并入现有 `status:changed` 事件链**——wguard 状态（每隧道的当前 IP / 上次重连 / 错误）并入 `core.StatusResponse`，前端订阅同一事件，不新增通道。
5. **配置 `wireguard.tunnels[]` 是监控真相源**；Discovery 仅作 UI 辅助（见第 6.1）。

### 4.3 数据流（一次监控周期，默认 30s）

```
Watcher tick（单 goroutine，串行处理各隧道，Watcher.mu 保护 Restart 串行）
  → 读 config.wireguard.tunnels（过滤 enabled）
  → 对每个 tunnel：
      svcState = Restarter.Status(name)          // missing → 记 LastError，跳过
      newIP    = Resolver.Resolve(domain)        // 直查 223.5.5.5，绕过 dnscache
      prev,had = prevIP[name]                    // 首次 had=false
      if !had:                                   // 首次：只记录，不重连
          prevIP[name] = newIP                   //   避免启动时无脑重启所有隧道
      else if newIP == prev:
          无变化
      else if now()-lastReconn[name] < cooldown: // 防抖/防风暴
          记 LastError="冷却中，跳过"
      else:
          同步调 Restarter.Restart(name)          // 不用异步 debounce
          成功 → prevIP=name、lastReconn=now、ReconnectCount++、清 LastError
          失败 → 不更新 prevIP（下次 tick 过冷却后重试），记 LastError
      记录状态：{name, domain, serviceState, currentIP, lastReconnectAt, reconnectCount, lastError}
  → emit status:changed（带 WireGuard 段）
```

### 4.4 生命周期

- `core.Start` 启动 wguard watcher（与 netwatch 同级启动）。
- `core.Stop` 停止 watcher；**不**主动断开任何隧道（与现有「停止不拆路由」原则一致）。
- watcher 仅在 `config.wireguard.enabled == true` 时执行监控；关闭时 idle。

---

## 5. 配置数据模型

### 5.1 config.json 新增顶层字段

```json
{
  "version": 1,
  "profiles": [ ... ],
  "wireguard": {
    "enabled": true,
    "pollIntervalSeconds": 30,
    "reconnectCooldownSeconds": 60,
    "dnsServers": ["223.5.5.5", "119.29.29.29"],
    "tunnels": [
      {
        "name": "wg0",
        "endpointDomain": "home.example.com",
        "enabled": true
      }
    ]
  },
  "logLevel": "info"
}
```

### 5.2 字段语义

| 字段 | 必填 | 默认 | 说明 |
|---|---|---|---|
| `wireguard.enabled` | 否 | `false` | 总开关。`false` 时 watcher idle，不做任何监控/重启 |
| `wireguard.pollIntervalSeconds` | 否 | `30` | DNS 查询轮询间隔。范围 `[10, 3600]` |
| `wireguard.reconnectCooldownSeconds` | 否 | `60` | 同一隧道两次重连间的最小间隔，防抖/防风暴。范围 `[0, 3600]` |
| `wireguard.dnsServers` | 否 | `["223.5.5.5","119.29.29.29"]` | 直查的 DNS 服务器列表，按序尝试，任一成功即用。至少 1 个 |
| `wireguard.tunnels[].name` | 是 | — | 隧道名，对应 `WireGuardTunnel$<name>` 服务的 `<name>` |
| `wireguard.tunnels[].endpointDomain` | 是 | — | 要监控的 DDNS 域名（不含端口；端口由隧道 `.conf` 的 `Endpoint` 自带，NetSwitcher 只监控域名 IP 变化并触发重连，重连时用原 conf 端口）。必须能被 `dnsServers` 解析出 A 记录 |
| `wireguard.tunnels[].enabled` | 否 | `true` | 单隧道开关 |

### 5.3 Go 结构（新增到 [internal/config/config.go](../../internal/config/config.go)）

```go
type Config struct {
    ... // 现有字段
    WireGuard *WireGuardConfig `json:"wireguard,omitempty"`
}

type WireGuardConfig struct {
    Enabled                  bool            `json:"enabled"`
    PollIntervalSeconds      int             `json:"pollIntervalSeconds,omitempty"`
    ReconnectCooldownSeconds int             `json:"reconnectCooldownSeconds,omitempty"`
    DnsServers               []string        `json:"dnsServers,omitempty"`
    Tunnels                  []WGTunnel      `json:"tunnels,omitempty"`
}

type WGTunnel struct {
    Name           string `json:"name"`
    EndpointDomain string `json:"endpointDomain"`
    Enabled        *bool  `json:"enabled,omitempty"` // 默认 true
}
```

`Config.applyDefaults()` 增加：当 `WireGuard != nil` 时填充各默认值（pollInterval=30、cooldown=60、dnsServers 兜底、enabled 三态指针化）。

### 5.4 配置校验（新增 `validateWireGuard`，在 `Validate` 里调用）

校验规则（保存时严格执行，整体回滚 + 字段级错误）：

1. `wireguard` 为空或 `enabled==false` → 跳过其余校验（合法）。
2. `pollIntervalSeconds` ∈ `[10, 3600]`，否则 `INVALID_CONFIG`。
3. `reconnectCooldownSeconds` ∈ `[0, 3600]`。
4. `dnsServers` 至少 1 个且每一项是合法 IPv4/IPv6（用 `netip.ParseAddr`）。
5. `tunnels[].name` 非空；`tunnels[].endpointDomain` 非空且是合法域名（含至少一个 `.`，无端口、无 scheme）。
6. `tunnels[].name` 不重复（同 name 重复 → `DUPLICATE_RULE`）。

错误码沿用现有：`CodeInvalidConfig` / `CodeMissingField` / `CodeDuplicateRule`。

---

## 6. 核心模块详解（internal/wguard）

### 6.1 Discovery（UI 辅助，非运行时热路径）

**职责**：帮用户发现本机已安装的隧道并尽量预填域名。**不在每次 tick 调用**，仅由前端「扫描隧道」按钮触发。

```go
type DiscoveredTunnel struct {
    Name           string // 来自 WireGuardTunnel$<name>
    ServiceRunning bool
    EndpointDomain string // 尽力从 .conf 提取；读不到则 ""
    ConfReadable   bool   // .conf 明文可读？false 表示加密/缺失，需用户手填
}

type Discovery interface {
    Scan() ([]DiscoveredTunnel, error)
}
```

**实现 `ServiceDiscovery`**：
1. `sc query type=service` 枚举所有服务，过滤 `WireGuardTunnel$` 前缀，提取 `<name>`。
2. 对每个 `<name>`，查询服务状态（`RUNNING` / `STOPPED`）。
3. 尝试在候选路径找明文 conf 并解析 `[Peer] Endpoint`：
   - `%ProgramFiles%\WireGuard\Data\Configurations\<name>.conf`
   - 用户自定义路径（未来扩展）
4. **DPAPI 加密约束**：官方 UI 安装的隧道 conf 为 `<name>.conf.dpapi`（SYSTEM 账户 DPAPI 加密），管理员进程**读不到明文**。此时 `EndpointDomain=""`、`ConfReadable=false`，前端提示用户手填。

### 6.2 Resolver（DNS 查询，可注入）

```go
type Resolver interface {
    // Resolve 对 domain 做一次 A 记录查询，返回解析到的 IP。
    // 多 dnsServers 按序尝试，任一成功即返回。全部失败返回 error。
    Resolve(domain string) (netip.Addr, error)
}
```

**实现 `DNSResolver`**：
- 用 `github.com/miekg/dns` 构造 A 记录查询（**第一版仅 IPv4 / A 记录**，与 NetSwitcher 整体 IPv4-only 一致；AAAA / IPv6 端点非目标）。
- 遍历 `dnsServers`，每个发 UDP 查询（超时 3s）。任一成功且 answer 非空 → 返回第一个 A 记录。
- 全部 UDP 失败时，对该服务器重试 TCP（大响应 / UDP 被截断兜底）。
- 解析结果**不进**任何本机缓存；watcher 自己持有 `map[tunnel]prevIP` 做内存 diff。

### 6.3 Restarter（重连动作，可注入 —— 升级路径锚点）

```go
type Restarter interface {
    // Restart 重启 WireGuardTunnel$<name> 服务。
    Restart(tunnelName string) error
    // Status 返回服务当前状态（running/stopped/missing）。
    Status(tunnelName string) (ServiceState, error)
}

type ServiceState string
const (
    ServiceRunning  ServiceState = "running"
    ServiceStopped  ServiceState = "stopped"
    ServiceMissing  ServiceState = "missing"
)
```

**实现 `ServiceRestarter`**（第一版，路线 A）：
- `sc stop WireGuardTunnel$<name>` → 等待 `STOPPED`（轮询，超时 15s）。
- `sc start WireGuardTunnel$<name>` → 等待 `RUNNING`（轮询，超时 15s）。
- 用现有 [pkg/winutil](../../pkg/winutil/exec_windows.go) 的 `HideWindow` 包裹每个 `exec.Command`（不闪黑窗，与项目惯例一致）。
- 输出 GBK 解码（中文 Windows `sc.exe` 可能输出 GBK，复用 [internal/routeengine](../../internal/routeengine/exec.go) 的解码思路）。
- 「服务不存在」识别为 `ServiceMissing`（幂等不报错），让前端提示用户该隧道未安装。

> 未来路线 C 升级：新增 `WgctrlRestarter implements Restarter`，内部调 `wgctrl.ConfigureDevice(UpdateOnly=true, Endpoint=newIP)`，在 core 装配处替换一行即可，调用方零改动。

### 6.4 Watcher（周期编排）

```go
type Watcher struct {
    cfg        func() *config.WireGuardConfig  // 读最新配置（每次 tick 重新读，热生效）
    resolver   Resolver
    restarter  Restarter
    clock      func() time.Time                // 可注入；生产 time.Now，测试用假时钟
    log        *slog.Logger

    mu         sync.Mutex                      // 串行化 Restart（手动+自动重连）
    prevIP     map[string]netip.Addr           // tunnelName → 上次解析 IP（成功重连后才更新）
    lastReconn map[string]time.Time            // tunnelName → 上次重连时间（冷却判定）
    states     map[string]TunnelState          // tunnelName → 最新状态（供 status 推送）
    stop       chan struct{}
}

type TunnelState struct {
    Name            string         `json:"name"`
    Domain          string         `json:"domain"`
    ServiceState    ServiceState   `json:"serviceState"`
    CurrentIP       string         `json:"currentIP"`
    LastReconnectAt time.Time      `json:"lastReconnectAt"`
    ReconnectCount  int            `json:"reconnectCount"`
    LastError       string         `json:"lastError,omitempty"`
}
```

**tick 逻辑**（伪代码）：

```
for tick in every pollIntervalSeconds:
    cfg := readConfig()
    if cfg == nil || !cfg.Enabled: continue
    for tunnel in cfg.Tunnels where IsEnabled(tunnel):
        state := pollOne(tunnel)         // 解析 + diff + 可能重连
        states[tunnel.Name] = state
    emitStatus()                          // 并入 core status:changed
```

`pollOne(tunnel)`（同步；持有 `Watcher.mu` 保护 Restart 串行）：

```
svcState := restarter.Status(tunnel.Name)
if svcState == missing:
    return state(lastError="隧道服务未安装")        // 跳过，不重连

newIP, err := resolver.Resolve(tunnel.EndpointDomain)
if err != nil:
    return state(lastError="DNS 解析失败: "+err)    // 不动 prevIP，下次成功再比较

prev, hadPrev := prevIP[tunnel.Name]
if !hadPrev:
    prevIP[tunnel.Name] = newIP                     // 首次：只记录，不重连
    return state(currentIP=newIP)                   //   避免启动时无脑重启所有隧道
if newIP == prev:
    return state(currentIP=newIP)                   // 无变化

if clock() - lastReconn[tunnel.Name] < cooldownSeconds:
    return state(currentIP=newIP, lastError="冷却中，跳过本次重连")

if err := restarter.Restart(tunnel.Name); err != nil:
    // 失败：不更新 prevIP，下次 tick（过冷却）会再次检测到变化并重试
    return state(currentIP=newIP, lastError="重启失败: "+err)

prevIP[tunnel.Name]     = newIP                      // 成功才更新
lastReconn[tunnel.Name] = clock()
ReconnectCount++
return state(currentIP=newIP, lastReconnectAt=clock())
```

> **时钟可注入**：`clock()` 与 tick 调度通过接口/函数注入，测试用假时钟推进，不依赖真实睡眠（项目现有 [internal/core/debouncer_test.go](../../internal/core/debouncer_test.go) 已是这种风格）。

---

## 7. 错误处理

| 场景 | 行为 |
|---|---|
| DNS 查询全失败（网络断） | 记 `LastError`，**不清空** `prevIP`（避免恢复后误判无变化）；不重连；下次 tick 重试 |
| DNS 返回与上次相同 | 不重连，正常更新 `CurrentIP` |
| 隧道服务 `missing` | 记 `LastError="隧道服务未安装"`，跳过；前端提示用户检查隧道名/安装 |
| `sc stop/start` 失败 | 记 `LastError="重启失败: ..."`；冷却期内不重试，下个 tick 且过冷却再试 |
| 短时间内 IP 反复抖动 | `reconnectCooldownSeconds`（默认 60s）防抖，避免重启风暴；tick 定时轮询本身不抖动 |
| 配置 `wireguard` 段非法 | `config.Load` 校验失败 → 用上一份合法配置继续（复用现有 §14 容错） |
| watcher panic | 单 goroutine `recover`，记 error，下个 tick 继续（不拖垮 core） |

**幂等**：Restart 多次结果一致；状态查询只读。

---

## 8. UI 集成（Wails + Svelte）

### 8.1 新增页面「WireGuard」（左侧导航新增一项）

页面内容：

- **顶部开关**：总开关（`wireguard.enabled`），轮询间隔、冷却、DNS 服务器（设置区，可折叠）。
- **「扫描隧道」按钮**：调 `ScanTunnels()`，把结果填入编辑区草稿。
- **隧道列表**：每条一行卡片
  - 隧道名、Endpoint 域名、enabled 开关
  - 当前状态：服务状态（running/stopped/missing）+ 当前解析 IP + 上次重连时间 + 重连次数 + LastError（红字）
  - 「立即重连」按钮（手动触发，绕过冷却）
  - 删除按钮
- **「新增隧道」**：手填 name + domain。
- 底部「保存」：写回 `config.wireguard`，触发 core reload（热生效，无需重启应用）。

### 8.2 appapi 新增方法（[appapi/appapi.go](../../appapi/appapi.go)）

```go
// 状态随现有 GetStatus / status:changed 一并返回（StatusResponse 增加 WireGuard 段）
type API struct{ ... }
func (a *API) GetWireGuardStatus() ([]wguard.TunnelState, error)
func (a *API) ScanTunnels() ([]wguard.DiscoveredTunnel, error)
func (a *API) ReconnectTunnel(name string) error   // 手动重连，绕过冷却
func (a *API) SaveWireGuardConfig(cfg config.WireGuardConfig) error
```

`SaveWireGuardConfig` 实现沿用现有 `SaveProfile` 模式：`GetConfig → 改 WireGuard 段 → SaveConfig`（原子写 + watcher 抑制 + 触发 apply/reload）。

### 8.3 StatusResponse 扩展

`core.StatusResponse` 增加：

```go
WireGuard []wguard.TunnelState `json:"wireguard,omitempty"`
```

`core.applyOnce` 末尾追加 `WireGuard: c.wguard.States()`（只读快照）。前端 Status 页和 WireGuard 页都订阅同一 `status:changed` 事件。

---

## 9. 测试策略

### 9.1 单元测试（必须，mock 注入）

- **`Resolver`**：mock 返回固定 IP / 失败；验证多 dnsServers 按序、UDP→TCP 兜底逻辑（用 `miekg/dns` 的 mock server 或接口 mock）。
- **`Restarter`**：mock `Status`/`Restart` 返回各种 ServiceState；验证 `ServiceMissing` 幂等、超时处理。生产 `ServiceRestarter` 的命令构造用真 `sc.exe` 但不在 CI 跑（集成测试）。
- **`Watcher` 核心 diff/冷却/重试**（重点）：
  - IP 变化 → 触发 Restart
  - IP 不变 → 不触发
  - 首次解析（无 prevIP）→ 只记录，不重启
  - 冷却期内 IP 再变 → 不触发，记 LastError
  - Restart 失败 → 不更新 prevIP，下次 tick（过冷却）重试
  - DNS 失败 → 不动 prevIP，恢复后能正确比较
  - 多隧道互不干扰
  - 手动重连与自动重连并发 → `mu` 串行化 Restart
- **`config.validateWireGuard`**：所有校验规则正反例（pollInterval 越界、dnsServers 空、域名非法、name 重复）。
- **`Discovery`**：mock `sc query` 输出，解析 `WireGuardTunnel$` 前缀、明文 conf `Endpoint` 提取、加密 conf 标记 `ConfReadable=false`。

### 9.2 集成测试（真机，手工/VM）

- 装一个官方 WireGuard 隧道，Endpoint 指向一个可控 DDNS 域名。
- 改 DNS 记录（或改 hosts 模拟）→ 观察 ≤ `pollInterval` 内检测到变化并自动重连、隧道恢复。
- 验证冷却：快速连续改 IP，确认不会重启风暴。
- 验证「扫描隧道」能列出已装隧道；加密 conf 场景提示手填。

### 9.3 回归

- `go test -race ./...` 现有用例全绿（wguard 不影响 netwatch/routeengine）。

---

## 10. 实现阶段（高层，writing-plans 阶段细化）

每阶段提交一次。严格顺序。

1. **配置层**：`config.WireGuardConfig` 结构 + `applyDefaults` + `validateWireGuard` + 单测。
2. **wguard 核心**：`Resolver`/`Restarter`/`Discovery` 接口 + 生产实现 + `Watcher` + 单测（全 mock）。
3. **core 集成**：`core.Core` 装配 wguard watcher，`StatusResponse` 扩展，启动/停止。
4. **appapi**：4 个新方法 + StatusResponse 透传。
5. **前端**：WireGuard 页面 + 导航 + 订阅 status。
6. **集成验证**：真机/VM 跑通 DDNS 变更自动重连。

---

## 11. 风险与边界

| 风险 | 缓解 |
|---|---|
| 官方 conf 经 DPAPI 加密，读不到域名 | Discovery 是 best-effort；`wireguard.tunnels[].endpointDomain` 必填，用户手填一次即可。运行时不依赖读 conf |
| `sc.exe` 中文输出 GBK | 复用 routeengine 的 `simplifiedchinese.GBK` 解码 |
| 重启隧道瞬间断连影响用户 | 秒级，且仅在 IP 真变化时；`reconnectCooldownSeconds` 防止频繁；UI 显示重连时刻 |
| DDNS 提供商自身 TTL 慢 | 可配 `dnsServers` 换更快的 DNS；`pollInterval` 可调小（下限 10s） |
| 公共 DNS 被污染/被墙 | `dnsServers` 可配置，用户可换；多服务器容错 |
| watcher 拖累 core | watcher 独立 goroutine + `recover`；DNS 查询带超时；不阻塞 apply |
| 非官方客户端（非 `WireGuardTunnel$` 模型） | 第一版不支持；`ServiceMissing` 时前端明确提示 |
| 多隧道并发重启 | 每隧道独立冷却 + `mu` 串行化 Restart（sc.exe 调用本就快） |

---

## 12. 未来升级路径（非本期）

- **路线 C（零断连）**：实现 `WgctrlRestarter`，用 `wgctrl.ConfigureDevice(UpdateOnly=true)` 运行时 set peer endpoint。需先验证 wgctrl Windows 后端 [Issue #146](https://github.com/WireGuard/wgctrl-go/issues/146) 已修复。因 `Restarter` 已接口化，切换成本仅一个实现文件 + 装配处一行。
- **多客户端支持**：`Discovery`/`Restarter` 抽象已就位，可加 Tailscale / 第三方客户端适配。
- **服务挂了自动拉起**：watcher 可扩展为「IP 变 → 重连」+「服务意外停止 → 拉起」双职责。

---

**规格结束。** 审阅通过后转入 writing-plans 产出可执行实现计划。
