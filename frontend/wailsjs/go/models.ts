/*
 _       __      _ __
| |     / /___ _(_) /____
| | /| / / __ `/ / / ___/
| |/ |/ / /_/ / / (__  )
|__/|__/\__,_/_/_/____/
The electron alternative for Go
(c) Lea Anthony 2019-present
*/

// Hand-mirrored from the Go structs. Field names match the JSON wire format:
// ifacemgr.Interface marshals with capitalised fields (no json tags); other
// types use their explicit camelCase tags.

// ----- config.Config / Profile / Rule -----

export interface MetricPolicy {
  preferredInterface?: string;
  preferredMetric?: number;
  othersMetric?: number;
}

export interface Rule {
  id: string;
  destination: string;
  viaInterface: string;
  viaGateway: string; // "auto" or an IPv4 literal
  metric?: number;
  enabled?: boolean;
}

export interface NrptRule {
  id: string;
  domain: string;
  nameServers: string[];
  enabled?: boolean;
}

export interface Profile {
  id: string;
  name: string;
  rules: Rule[];
  defaultRouteInterface?: string;
  autoManageMetrics?: boolean;
  metricPolicy?: MetricPolicy;
  nrptRules?: NrptRule[];
}

export interface Config {
  $schema?: string;
  version: number;
  activeProfile: string;
  profiles: Profile[];
  logLevel?: string;
  wireguard?: WireGuardConfig;
}

// ----- ifacemgr.Interface (capitalised field names — no json tags) -----

export interface Interface {
  Index: number;
  Name: string;
  FriendlyName: string;
  MAC: string;
  IPv4: string[];
  Gateways: string[];
  IsUp: boolean;
  Metric: number;
  MediaType: string;
  IfType: number;
}

// ----- state.Entry (route records) -----

export interface Entry {
  destination: string;
  gateway: string;
  interface: string;
  ifIndex: number;
  metric: number;
}

// ----- routeengine.ApplyResult + sub-types -----

export interface SkippedRule {
  ruleId: string;
  destination: string;
  viaInterface: string;
  reason: string;
}

export interface RuleError {
  ruleId?: string;
  destination?: string;
  op: string;
  message: string;
}

export interface MetricChange {
  interface: string;
  newMetric: number;
}

export interface NrptChange {
  namespace: string;
  op: string;
}

export interface ApplyResult {
  applied: Entry[] | null;
  removed: Entry[] | null;
  skipped: SkippedRule[] | null;
  errors: RuleError[] | null;
  metrics: MetricChange[] | null;
  nrpt: NrptChange[] | null;
  at: string;
  reason: string;
}

// ----- conflict.Conflict -----

export interface Conflict {
  type: string; // "vpn_present" | "external_override"
  description: string;
  interface?: string;
  destination?: string;
}

// ----- core.StatusResponse -----

export interface StatusResponse {
  interfaces: Interface[];
  activeProfile: Profile | null;
  lastResult: ApplyResult;
  managedRoutes: Entry[];
  conflicts: Conflict[] | null;
  snapshotAt: string;
  wireguard?: TunnelState[];
}

// ----- appapi.RouteRow (Routes page) -----

export interface RouteRow {
  destinationPrefix: string;
  nextHop: string;
  interfaceIndex: number;
  interfaceAlias: string;
  routeMetric: number;
  interfaceMetric: number;
  source: string; // "managed" | "system" | "suspect"
}

// ----- appapi.AppInfo (Settings page) -----

export interface AppInfo {
  version: string;
  elevated: boolean;
  engineOn: boolean;
  configPath: string;
  statePath: string;
  logDir: string;
  pipeName?: string;
}

// ----- appapi.UpdateInfo (Settings page — update check) -----

export interface UpdateInfo {
  currentVersion: string;
  latestVersion: string;
  hasUpdate: boolean; // true only for release builds behind latest
  isDevBuild: boolean; // true when current isn't a clean vX.Y.Z
  releaseURL: string;
  releaseNotes: string;
  publishedAt: string; // RFC3339, empty if unknown
  zipURL: string;
  error: string; // empty on success; user-facing message on failure
  errorKind: string; // "" | "network" | "notfound" | "http" | "parse" | "unknown"
}

// ----- config.WireGuardConfig / WGTunnel -----

export interface WGTunnel {
  name: string;
  endpointDomain: string;
  enabled?: boolean;
}

export interface WireGuardConfig {
  enabled: boolean;
  pollIntervalSeconds?: number;
  reconnectCooldownSeconds?: number;
  dnsServers?: string[];
  tunnels?: WGTunnel[];
}

// ----- wguard.TunnelState (status push) -----

export interface TunnelState {
  name: string;
  domain: string;
  serviceState: "running" | "stopped" | "missing";
  currentIP: string;
  lastReconnectAt: string; // RFC3339; zero value → ""
  reconnectCount: number;
  lastError?: string;
}

// ----- wguard.DiscoveredTunnel (Scan button) -----

export interface DiscoveredTunnel {
  name: string;
  serviceRunning: boolean;
  endpointDomain: string;
  confReadable: boolean;
}
