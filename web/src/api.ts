import type { AuthSnapshot, ClientError, CompressionStats, Config, DashboardData, LogSnapshot, Signal, Status } from "./types";

const KEY = "relaywarden-key";

export class MissingKeyError extends Error {}

type ClientErrorReporter = (error: ClientError) => void;
let clientErrorReporter: ClientErrorReporter | null = null;

export function setClientErrorReporter(reporter: ClientErrorReporter | null): void {
  clientErrorReporter = reporter;
}

function reportClientError(path: string, method: string, status: number | undefined, message: string): void {
  if (!clientErrorReporter) return;
  clientErrorReporter({ time: new Date().toISOString(), method, path: path.split("?", 1)[0], status, message: message.slice(0, 240) });
}

export function getKey(): string {
  try {
    return sessionStorage.getItem(KEY) ?? "";
  } catch {
    return "";
  }
}

export function setKey(key: string): void {
  try {
    sessionStorage.setItem(KEY, key);
  } catch {
    // sessionStorage can be unavailable in hardened browser modes.
  }
}

export function clearKey(): void {
  try {
    sessionStorage.removeItem(KEY);
  } catch {
    // ignore
  }
}

async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const key = getKey();
  if (!key) throw new MissingKeyError("management key required");
  const headers = new Headers(init.headers);
  headers.set("Authorization", `Bearer ${key}`);
  if (init.body && !headers.has("Content-Type")) headers.set("Content-Type", "application/json");
  const method = init.method ?? "GET";
  let res: Response;
  try {
    res = await fetch(path, { ...init, headers, cache: "no-store" });
  } catch (err) {
    reportClientError(path, method, undefined, err instanceof Error ? err.message : "Failed fetch");
    throw err;
  }
  if (res.status === 401 || res.status === 403) {
    clearKey();
    reportClientError(path, method, res.status, "management key rejected");
    throw new MissingKeyError("management key rejected");
  }
  if (!res.ok) {
    let message = `${res.status} ${res.statusText}`;
    try {
      const body = await res.json();
      message = body?.error?.message ?? body?.message ?? message;
    } catch {
      // keep status text
    }
    reportClientError(path, method, res.status, message);
    throw new Error(message);
  }
  if (res.status === 204) return undefined as T;
  return (await res.json()) as T;
}

export async function loadDashboard(): Promise<DashboardData> {
  const [status, stats, signals, routing, config] = await Promise.all([
    request<Status>("/v0/management/relaywarden/status"),
    request<CompressionStats>("/v0/management/relaywarden/compression/stats"),
    request<{ signals: Signal[] }>("/v0/management/relaywarden/signals?limit=100"),
    request<{ auths: AuthSnapshot[] }>("/v0/management/relaywarden/routing"),
    request<Config>("/v0/management/relaywarden/config"),
  ]);
  return { status, stats, signals: signals.signals ?? [], auths: routing.auths ?? [], config };
}

export async function loadLogs(options: { limit?: number; level?: string; event?: string } = {}): Promise<LogSnapshot> {
  const query = new URLSearchParams();
  if (options.limit) query.set("limit", String(options.limit));
  if (options.level) query.set("level", options.level);
  if (options.event) query.set("event", options.event);
  const suffix = query.toString();
  return request<LogSnapshot>(`/v0/management/relaywarden/logs${suffix ? `?${suffix}` : ""}`);
}

export async function clearLogs(): Promise<void> {
  await request<void>("/v0/management/relaywarden/logs/clear", { method: "POST" });
}

export async function patchConfig(patch: unknown): Promise<void> {
  await request("/v8/management/config/plugins/configs/relaywarden", {
    method: "PATCH",
    body: JSON.stringify(patch),
  });
}

export async function previewCompression(text: string, format: string): Promise<{
  enabled: boolean;
  shadow: boolean;
  filter: string;
  before: number;
  after: number;
  saved: number;
  output: string;
}> {
  return request("/v0/management/relaywarden/compression/preview", {
    method: "POST",
    body: JSON.stringify({ text, format }),
  });
}

export function formatBytes(n: number): string {
  if (!Number.isFinite(n) || n === 0) return "0 B";
  const units = ["B", "KB", "MB", "GB"];
  let v = Math.abs(n);
  let i = 0;
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024;
    i++;
  }
  return `${n < 0 ? "-" : ""}${v.toFixed(i === 0 ? 0 : 1)} ${units[i]}`;
}

function locale(): string {
  return document.documentElement.lang || "zh-CN";
}

export function formatNumber(n: number): string {
  return new Intl.NumberFormat(locale()).format(n);
}

export function formatTime(iso: string): string {
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return iso;
  return d.toLocaleTimeString(locale(), { hour12: false });
}
