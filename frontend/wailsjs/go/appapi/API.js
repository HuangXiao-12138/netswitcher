/*
 _       __      _ __
| |     / /___ _(_) /____
| | /| / / __ `/ / / ___/
| |/ |/ / /_/ / / (__  )
|__/|__/\__,_/_/_/____/
The electron alternative for Go
(c) Lea Anthony 2019-present
*/

// Hand-written bindings. Wails injects window.go.<package>.<Type>.<Method> at
// runtime; these wrappers give the frontend typed call sites.

export function IsElevated() {
  return window.go.appapi.API.IsElevated();
}

export function IsMaximised() {
  return window.go.appapi.API.IsMaximised();
}

export function EngineActive() {
  return window.go.appapi.API.EngineActive();
}

export function RelaunchElevated() {
  return window.go.appapi.API.RelaunchElevated();
}

export function Quit() {
  return window.go.appapi.API.Quit();
}

export function AutoStartInstalled() {
  return window.go.appapi.API.AutoStartInstalled();
}

export function InstallAutoStart() {
  return window.go.appapi.API.InstallAutoStart();
}

export function UninstallAutoStart() {
  return window.go.appapi.API.UninstallAutoStart();
}

export function GetStatus() {
  return window.go.appapi.API.GetStatus();
}

export function GetConfig() {
  return window.go.appapi.API.GetConfig();
}

export function SaveConfig(config) {
  return window.go.appapi.API.SaveConfig(config);
}

export function SaveProfile(profile) {
  return window.go.appapi.API.SaveProfile(profile);
}

export function DeleteProfile(id) {
  return window.go.appapi.API.DeleteProfile(id);
}

export function SetActiveProfile(id) {
  return window.go.appapi.API.SetActiveProfile(id);
}

export function DeactivateProfile() {
  return window.go.appapi.API.DeactivateProfile();
}

export function ApplyNow() {
  return window.go.appapi.API.ApplyNow();
}

export function GetRouteTable() {
  return window.go.appapi.API.GetRouteTable();
}

export function GetDefaultRouteInterface() {
  return window.go.appapi.API.GetDefaultRouteInterface();
}

export function Ping(target) {
  return window.go.appapi.API.Ping(target);
}

export function Tracert(target) {
  return window.go.appapi.API.Tracert(target);
}

export function StopDiag() {
  return window.go.appapi.API.StopDiag();
}

export function SubscribeLogs(level) {
  return window.go.appapi.API.SubscribeLogs(level);
}

export function RecentLogs(n) {
  return window.go.appapi.API.RecentLogs(n);
}

export function GetAppInfo() {
  return window.go.appapi.API.GetAppInfo();
}

export function GetLogLevel() {
  return window.go.appapi.API.GetLogLevel();
}

export function SetLogLevel(level) {
  return window.go.appapi.API.SetLogLevel(level);
}

export function OpenLogFolder() {
  return window.go.appapi.API.OpenLogFolder();
}

export function CheckUpdate() {
  return window.go.appapi.API.CheckUpdate();
}

export function OpenURL(url) {
  return window.go.appapi.API.OpenURL(url);
}

export function PerformUpdate() {
  return window.go.appapi.API.PerformUpdate();
}

export function CancelUpdate() {
  return window.go.appapi.API.CancelUpdate();
}

export function GetWireGuardStatus() {
  return window.go.appapi.API.GetWireGuardStatus();
}

export function ScanTunnels() {
  return window.go.appapi.API.ScanTunnels();
}

export function ReconnectTunnel(name) {
  return window.go.appapi.API.ReconnectTunnel(name);
}

export function SaveWireGuardConfig(cfg) {
  return window.go.appapi.API.SaveWireGuardConfig(cfg);
}
