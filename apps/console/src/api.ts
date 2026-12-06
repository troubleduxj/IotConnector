/**
 * 网关 REST API 客户端（经 Vite 代理 /api → gateway）。
 * 认证：令牌存 localStorage，全部请求自动附带 Authorization；401 触发全局登出事件。
 * 统一经 apiJson / apiVoid 校验 HTTP 状态码，并将路径参数做 encodeURIComponent。
 */

import type {
  AlarmEvent,
  AlarmRule,
  NotificationConfig,
  Recipe,
  RecipeDownloadRecord,
} from './shared';
export type { AlarmEvent, AlarmRule, NotificationConfig, Recipe, RecipeDownloadRecord };

const TOKEN_KEY = 'fb_token';
const GATEWAY_URL = (import.meta.env?.VITE_GATEWAY_URL as string | undefined)?.replace(/\/$/, '') ?? '';
export type ConsoleRole = 'admin' | 'engineer' | 'operator' | 'viewer';
export interface ConsoleUser {
  id: string;
  username: string;
  role: ConsoleRole;
}

export class ApiError extends Error {
  status: number;
  code?: string;
  details?: string[];
  constructor(message: string, status: number, code?: string, details?: string[]) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.details = details;
  }
}

export function getToken(): string | null {
  if (typeof localStorage === 'undefined') return null;
  return localStorage.getItem(TOKEN_KEY);
}

export function setToken(token: string | null): void {
  if (typeof localStorage === 'undefined') return;
  if (token) localStorage.setItem(TOKEN_KEY, token);
  else localStorage.removeItem(TOKEN_KEY);
}

/** Optional direct Go gateway target for cutover testing; empty keeps same-origin proxy behavior. */
export function gatewayUrl(path: string): string {
  return GATEWAY_URL ? `${GATEWAY_URL}${path}` : path;
}

/** 换取 WebSocket 一次性票据；网关不支持（404/501）或未登录时返回 null。 */
export async function fetchWsTicket(): Promise<string | null> {
  if (!getToken()) return null;
  try {
    const res = await apiFetch('/api/auth/ws-ticket', { method: 'POST' });
    if (!res.ok) return null;
    const body = (await res.json()) as { ticket?: string };
    return body.ticket ?? null;
  } catch {
    return null;
  }
}

/** 401 时由 apiFetch 派发，App 捕获后切回登录页 */
export const AUTH_EXPIRED_EVENT = 'fb-auth-expired';

export async function apiFetch(url: string, init?: RequestInit): Promise<Response> {
  const token = getToken();
  const headers = new Headers(init?.headers);
  if (token) headers.set('Authorization', `Bearer ${token}`);
  const res = await fetch(gatewayUrl(url), { ...init, headers });
  if (res.status === 401 && getToken()) {
    setToken(null);
    if (typeof window !== 'undefined') {
      window.dispatchEvent(new Event(AUTH_EXPIRED_EVENT));
    }
  }
  return res;
}

async function parseError(res: Response, fallback: string): Promise<ApiError> {
  const body = (await res.json().catch(() => ({}))) as {
    error?: string;
    code?: string;
    details?: string[];
  };
  const parts = [body.error, ...(body.details ?? []).slice(0, 5)].filter(Boolean);
  let msg = parts.join('\n');
  if (!msg) {
    msg = res.status === 403 ? '权限不足 (HTTP 403)' : `${fallback} (HTTP ${res.status})`;
  }
  return new ApiError(msg, res.status, body.code, body.details);
}

/** 统一 JSON 请求：自动校验 res.ok，失败抛出带 HTTP 状态与服务端明细的 ApiError。 */
export async function apiJson<T>(url: string, init?: RequestInit, fallback = '请求失败'): Promise<T> {
  const res = await apiFetch(url, init);
  if (!res.ok) {
    throw await parseError(res, fallback);
  }
  return (await res.json()) as T;
}

/** 统一无返回体写请求（DELETE / POST 触发类）：自动校验 res.ok。 */
export async function apiVoid(url: string, init?: RequestInit, fallback = '操作失败'): Promise<void> {
  const res = await apiFetch(url, init);
  if (!res.ok) {
    throw await parseError(res, fallback);
  }
}

const enc = (segment: string | number): string => encodeURIComponent(String(segment));

const jsonPut = (body: unknown): RequestInit => ({
  method: 'PUT',
  headers: { 'content-type': 'application/json' },
  body: JSON.stringify(body),
});

const jsonPost = (body: unknown): RequestInit => ({
  method: 'POST',
  headers: { 'content-type': 'application/json' },
  body: JSON.stringify(body),
});

export interface HistoryPoint {
  t: string;
  avg: number;
  min: number;
  max: number;
  n: number;
  quality?: string;
  strVal?: string;
}

export interface HistoryStats {
  min: number | null;
  max: number | null;
  avg: number | null;
  stdDev: number | null;
  count: number;
}

export interface HistorySeries {
  tagId: string;
  name?: string;
  unit?: string;
  /** Bool 位号 val 已编码 0/1，展示层解码为 false/true */
  dataType?: string;
  engMin?: number | null;
  engMax?: number | null;
  intervalSec?: number;
  points: HistoryPoint[];
  stats?: HistoryStats;
  error?: string;
}

export interface HistoryResponse {
  ok: boolean;
  source?: string;
  start: number;
  end: number;
  intervalSec: number;
  series: HistorySeries[];
  error?: string;
}

export async function fetchHistory(
  tagIds: string[],
  start: number,
  end: number,
  intervalSec?: number,
  signal?: AbortSignal,
  sinkId?: string,
): Promise<HistoryResponse> {
  const params = new URLSearchParams({
    tagIds: tagIds.join(','),
    start: String(start),
    end: String(end),
  });
  if (intervalSec) params.set('interval', String(intervalSec));
  if (sinkId) params.set('sinkId', sinkId);
  const body = await apiJson<HistoryResponse>(`/api/history?${params.toString()}`, { signal }, '历史数据查询失败');
  if (!body.ok) {
    throw new ApiError(body.error ?? '历史数据查询失败', 500);
  }
  return body;
}

// ===== 告警（PRD FR-M10-01）=====

export interface AlarmsResponse {
  rules: AlarmRule[];
  active: AlarmEvent[];
  history: AlarmEvent[];
}

export const fetchAlarms = (): Promise<AlarmsResponse> =>
  apiJson<AlarmsResponse>('/api/alarms', undefined, '加载告警失败');

export const createAlarm = (rule: Omit<AlarmRule, 'id'>): Promise<AlarmRule> =>
  apiJson<AlarmRule>('/api/alarms', jsonPost(rule), '创建告警规则失败');

export const updateAlarm = (id: string, patch: Partial<AlarmRule>): Promise<AlarmRule> =>
  apiJson<AlarmRule>(`/api/alarms/${enc(id)}`, jsonPut(patch), '更新告警规则失败');

export const deleteAlarm = (id: string): Promise<void> =>
  apiVoid(`/api/alarms/${enc(id)}`, { method: 'DELETE' }, '删除告警规则失败');

// ===== 配置 CRUD（PRD FR-M2-01）=====

export interface GatewayTag {
  id: string;
  channelId: string;
  name: string;
  address: string;
  dataType: string;
  unit: string;
  scale: number;
  offset: number;
  engMin?: number;
  engMax?: number;
  description?: string;
}

export const fetchGatewayTags = (): Promise<GatewayTag[]> =>
  apiJson<GatewayTag[]>('/api/tags', undefined, '加载位号失败');

/** #22 / FR-M9-04 设备影子：reported = 真实上报值，desired = 写管道期望值 */
export interface TagShadow {
  tagId: string;
  name: string;
  channel: string;
  reported?: { value: number | string | boolean; quality: string; ts: number };
  desired?: { value: number | string | boolean; ts: number; by: string };
  /** pending = 期望值与上报值不一致（待收敛） */
  state: 'reported' | 'pending';
}

export const fetchShadow = (): Promise<{ shadows: TagShadow[]; pending: number }> =>
  apiJson<{ shadows: TagShadow[]; pending: number }>('/api/shadow', undefined, '加载设备影子失败');

export async function writeTagValue(
  tagId: string,
  value: number | string | boolean,
): Promise<{ ok: boolean; error?: string }> {
  const res = await apiFetch(`/api/tags/${enc(tagId)}/write`, jsonPost({ value }));
  const body = (await res.json().catch(() => ({}))) as { ok?: boolean; error?: string };
  if (!res.ok) {
    return { ok: false, error: body.error ?? (res.status === 403 ? '权限不足 (HTTP 403)' : `写入失败 (HTTP ${res.status})`) };
  }
  return { ok: Boolean(body.ok), error: body.error };
}

// ===== 通道 / 位号 配置 CRUD（PRD FR-M2-01）=====

export interface GatewayChannel {
  id: string;
  name: string;
  protocol: string;
  host: string;
  port: number;
  enabled: boolean;
  pollIntervalMs: number;
  params: Record<string, string | number | boolean>;
}

export interface GatewayConfigFull {
  channels: GatewayChannel[];
  tags: GatewayTag[];
  alarms: AlarmRule[];
  notifications: { enabled: boolean; webhookUrl: string };
}

export const fetchConfig = (): Promise<GatewayConfigFull> =>
  apiJson<GatewayConfigFull>('/api/config', undefined, '加载配置失败');

export const createChannel = (channel: Omit<GatewayChannel, 'id'>): Promise<GatewayChannel> =>
  apiJson<GatewayChannel>('/api/channels', jsonPost(channel), '创建通道失败');

export const updateChannel = (id: string, patch: Partial<GatewayChannel>): Promise<GatewayChannel> =>
  apiJson<GatewayChannel>(`/api/channels/${enc(id)}`, jsonPut(patch), '更新通道失败');

export const deleteChannel = (id: string): Promise<void> =>
  apiVoid(`/api/channels/${enc(id)}`, { method: 'DELETE' }, '删除通道失败');

/** 通道配置导出（FR-M2-05）：JSON 下载（含点位表） */
export async function exportChannelConfig(id: string, fallbackName: string): Promise<void> {
  const res = await apiFetch(`/api/channels/${enc(id)}/export`);
  if (!res.ok) throw await parseError(res, '导出通道配置失败');
  const blob = await res.blob();
  const m = /filename="([^"]+)"/.exec(res.headers.get('content-disposition') ?? '');
  const a = document.createElement('a');
  a.href = URL.createObjectURL(blob);
  a.download = m?.[1] ?? `${fallbackName}.channel.json`;
  a.click();
  URL.revokeObjectURL(a.href);
}

/** 通道配置导入（FR-M2-05）：服务端做协议参数 schema 校验 + 点位地址语法校验 */
export const importChannelConfig = (
  bundle: unknown,
): Promise<{ channel: GatewayChannel; importedTags: number }> =>
  apiJson<{ channel: GatewayChannel; importedTags: number }>('/api/channels/import', jsonPost(bundle), '导入通道失败');

// ===== 南向关系数据库（SQL / RDB）表发现与游标管理 =====

export interface RDBIntrospectTable {
  name: string;
  type: string;
}

export interface RDBIntrospectColumn {
  name: string;
  sqlType: string;
  suggestedDataType: string;
  suggestedAddress: string;
}

export interface RDBIntrospectResult {
  engine: string;
  tables?: RDBIntrospectTable[];
  table?: string;
  columns?: RDBIntrospectColumn[];
  preview?: Array<Record<string, unknown>>;
}

export interface RDBIntrospectRequest {
  table?: string;
  host?: string;
  port?: number;
  params?: Record<string, string | number | boolean>;
}

export async function introspectChannelRDB(
  channelId: string,
  req: RDBIntrospectRequest = {},
): Promise<RDBIntrospectResult> {
  const body = await apiJson<{ ok: boolean; result?: RDBIntrospectResult; error?: string }>(
    `/api/channels/${enc(channelId)}/rdb/introspect`,
    jsonPost(req),
    '发现关系库表结构失败',
  );
  if (!body.ok || !body.result) {
    throw new ApiError(body.error ?? '发现关系库表结构失败', 503);
  }
  return body.result;
}

export async function fetchChannelRDBCursor(
  channelId: string,
): Promise<{ ok: boolean; cursor: string; hasCursor: boolean }> {
  return apiJson<{ ok: boolean; cursor: string; hasCursor: boolean }>(
    `/api/channels/${enc(channelId)}/rdb/cursor`,
    undefined,
    '获取增量游标失败',
  );
}

export async function resetChannelRDBCursor(
  channelId: string,
  cursor = '',
): Promise<{ ok: boolean; cursor: string }> {
  return apiJson<{ ok: boolean; cursor: string }>(
    `/api/channels/${enc(channelId)}/rdb/cursor/reset`,
    jsonPost({ cursor }),
    '重置增量游标失败',
  );
}

// ===== 南向 Web API（HTTP / REST API）响应试探 =====

export interface HTTPProbeField {
  path: string;
  suggestedAddress: string;
  suggestedDataType: string;
  sampleValue: string;
}

export interface HTTPProbeResult {
  url: string;
  method: string;
  statusCode: number;
  durationMs: number;
  contentType: string;
  responseFormat: string;
  rawPreview: string;
  truncated?: boolean;
  fields: HTTPProbeField[];
}

export interface HTTPProbeRequest {
  endpoint?: string;
  host?: string;
  port?: number;
  params?: Record<string, string | number | boolean>;
}

export async function probeChannelHTTP(
  channelId: string,
  req: HTTPProbeRequest = {},
): Promise<HTTPProbeResult> {
  const body = await apiJson<{ ok: boolean; result?: HTTPProbeResult; error?: string }>(
    `/api/channels/${enc(channelId)}/http/probe`,
    jsonPost(req),
    '试探 Web API 响应失败',
  );
  if (!body.ok || !body.result) {
    throw new ApiError(body.error ?? '试探 Web API 响应失败', 503);
  }
  return body.result;
}

export async function fetchChannelHTTPCursor(
  channelId: string,
): Promise<{ ok: boolean; cursor: string; hasCursor: boolean }> {
  return apiJson<{ ok: boolean; cursor: string; hasCursor: boolean }>(
    `/api/channels/${enc(channelId)}/http/cursor`,
    undefined,
    '获取 HTTP 增量游标失败',
  );
}

export async function resetChannelHTTPCursor(
  channelId: string,
  cursor = '',
): Promise<{ ok: boolean; cursor: string }> {
  return apiJson<{ ok: boolean; cursor: string }>(
    `/api/channels/${enc(channelId)}/http/cursor/reset`,
    jsonPost({ cursor }),
    '重置 HTTP 增量游标失败',
  );
}

// ===== OPC UA 端点发现、节点树浏览与客户端证书 =====

export interface OPCUAEndpointInfo {
  endpointUrl: string;
  securityMode: string;
  securityPolicy: string;
  securityLevel: number;
  userTokenTypes?: string[];
  serverName?: string;
  serverProductUri?: string;
}

export interface OPCUABrowsedNode {
  nodeId: string;
  browseName: string;
  displayName: string;
  nodeClass: string;
  hasChildren: boolean;
  dataTypeName?: string;
  suggestedDataType?: string;
  writable: boolean;
  description?: string;
  sampleValue?: unknown;
  statusCode?: string;
}

export interface OPCUABrowseResult {
  parentNodeId: string;
  totalReturned: number;
  truncated: boolean;
  nodes: OPCUABrowsedNode[];
}

export interface OPCUABrowseRequest {
  nodeId?: string;
  maxNodes?: number;
  includeValues?: boolean;
  filter?: string;
  host?: string;
  port?: number;
  params?: Record<string, string | number | boolean>;
}

export interface OPCUACertInfo {
  subject: string;
  applicationUri: string;
  thumbprint: string;
  notAfter: string;
  autoGenerated: boolean;
}

export async function discoverChannelOPCUAEndpoints(
  channelId: string,
  req: { endpointUrl?: string; host?: string; port?: number; params?: Record<string, string | number | boolean> } = {},
): Promise<OPCUAEndpointInfo[]> {
  const body = await apiJson<{ ok: boolean; endpoints?: OPCUAEndpointInfo[]; error?: string }>(
    `/api/channels/${enc(channelId)}/opcua/endpoints`,
    jsonPost(req),
    '发现 OPC UA 服务端端点失败',
  );
  if (!body.ok) {
    throw new ApiError(body.error ?? '发现 OPC UA 服务端端点失败', 503);
  }
  return body.endpoints ?? [];
}

export async function browseChannelOPCUA(
  channelId: string,
  req: OPCUABrowseRequest = {},
): Promise<OPCUABrowseResult> {
  const body = await apiJson<
    { ok: boolean; error?: string } & Partial<OPCUABrowseResult>
  >(
    `/api/channels/${enc(channelId)}/opcua/browse`,
    jsonPost(req),
    '浏览 OPC UA 节点树失败',
  );
  if (!body.ok) {
    throw new ApiError(body.error ?? '浏览 OPC UA 节点树失败', 503);
  }
  return {
    parentNodeId: body.parentNodeId ?? req.nodeId ?? 'i=85',
    totalReturned: body.totalReturned ?? (body.nodes?.length ?? 0),
    truncated: Boolean(body.truncated),
    nodes: body.nodes ?? [],
  };
}

export async function fetchOPCUAClientCertInfo(): Promise<OPCUACertInfo> {
  const body = await apiJson<{ ok: boolean; error?: string } & Partial<OPCUACertInfo>>(
    '/api/system/opcua-cert?format=info',
    undefined,
    '获取 OPC UA 客户端证书信息失败',
  );
  if (!body.ok || !body.thumbprint) {
    throw new ApiError(body.error ?? '获取 OPC UA 客户端证书信息失败', 500);
  }
  return {
    subject: body.subject ?? '',
    applicationUri: body.applicationUri ?? '',
    thumbprint: body.thumbprint,
    notAfter: body.notAfter ?? '',
    autoGenerated: Boolean(body.autoGenerated),
  };
}

export async function downloadOPCUAClientCert(format: 'der' | 'pem' = 'der'): Promise<void> {
  const url = format === 'pem' ? '/api/system/opcua-cert?format=pem' : '/api/system/opcua-cert';
  const res = await apiFetch(url);
  if (!res.ok) throw await parseError(res, '下载 OPC UA 客户端证书失败');
  const blob = await res.blob();
  const a = document.createElement('a');
  a.href = URL.createObjectURL(blob);
  a.download = format === 'pem' ? 'factorybridge-opcua-client.pem' : 'factorybridge-opcua-client.der';
  a.click();
  URL.revokeObjectURL(a.href);
}

export interface BatchCreateTagsRequest {
  channelId?: string;
  skipDuplicates?: boolean;
  tags: Array<Omit<GatewayTag, 'id'>>;
}

export interface BatchCreateTagsResult {
  ok: boolean;
  created: GatewayTag[];
  createdCount: number;
  skipped: number;
  skippedAddresses: string[];
}

export const createTagsBatch = (req: BatchCreateTagsRequest): Promise<BatchCreateTagsResult> =>
  apiJson<BatchCreateTagsResult>('/api/tags/batch', jsonPost(req), '批量创建位号失败');

export interface BatchUpdateTagsRequest {
  tagIds: string[];
  patch: {
    dataType?: string;
    unit?: string;
    scale?: number;
    offset?: number;
    engMin?: number | null;
    engMax?: number | null;
    description?: string;
  };
}

export interface BatchUpdateTagsResult {
  ok: boolean;
  updatedCount: number;
  missingIds: string[];
}

export const updateTagsBatch = (req: BatchUpdateTagsRequest): Promise<BatchUpdateTagsResult> =>
  apiJson<BatchUpdateTagsResult>('/api/tags/batch', jsonPut(req), '批量修改位号失败');

export interface BatchDeleteTagsResult {
  ok: boolean;
  deletedCount: number;
  missingIds: string[];
}

export const deleteTagsBatch = (tagIds: string[]): Promise<BatchDeleteTagsResult> =>
  apiJson<BatchDeleteTagsResult>('/api/tags/batch-delete', jsonPost({ tagIds }), '批量删除位号失败');

// ===== 设备点表模板库（Device Profile / Tag Template Library）=====

export interface DeviceTemplateTag {
  key: string;
  address: string;
  dataType: string;
  unit?: string;
  scale: number;
  offset: number;
  engMin?: number;
  engMax?: number;
  description?: string;
}

export interface DeviceTemplate {
  id: string;
  name: string;
  vendor?: string;
  model?: string;
  category?: string;
  protocol: string;
  defaultPort: number;
  pollIntervalMs: number;
  defaultParams?: Record<string, string | number | boolean>;
  tags: DeviceTemplateTag[];
  description?: string;
  builtIn: boolean;
  updatedAt?: number;
}

export interface ApplyTemplateRequest {
  mode: 'create_channel' | 'append_tags';
  channelId?: string;
  channelName?: string;
  host?: string;
  port?: number;
  pollIntervalMs?: number;
  enabled?: boolean;
  params?: Record<string, string | number | boolean>;
  tagPrefix?: string;
  vars?: Record<string, string>;
  addressOffset?: number;
  skipDuplicates?: boolean;
}

export interface ApplyTemplateResponse {
  ok: boolean;
  mode: string;
  channel?: GatewayChannel;
  createdCount: number;
  skipped: number;
  skippedAddresses: string[];
  tags: GatewayTag[];
}

export async function fetchTemplates(filter?: { protocol?: string; category?: string }): Promise<DeviceTemplate[]> {
  const params = new URLSearchParams();
  if (filter?.protocol) params.set('protocol', filter.protocol);
  if (filter?.category) params.set('category', filter.category);
  const qs = params.toString();
  const body = await apiJson<{ ok: boolean; templates?: DeviceTemplate[]; error?: string }>(
    `/api/templates${qs ? `?${qs}` : ''}`,
    undefined,
    '加载设备模板库失败',
  );
  if (!body.ok) {
    throw new ApiError(body.error ?? '加载设备模板库失败', 500);
  }
  return body.templates ?? [];
}

export async function createTemplate(
  payload: Omit<DeviceTemplate, 'id' | 'builtIn' | 'updatedAt'> | { format: string; template: Omit<DeviceTemplate, 'id' | 'builtIn' | 'updatedAt'> },
): Promise<DeviceTemplate> {
  const body = await apiJson<{ ok: boolean; template?: DeviceTemplate; error?: string }>(
    '/api/templates',
    jsonPost(payload),
    '创建设备模板失败',
  );
  if (!body.ok || !body.template) {
    throw new ApiError(body.error ?? '创建设备模板失败', 400);
  }
  return body.template;
}

export async function updateTemplate(
  id: string,
  payload: Omit<DeviceTemplate, 'id' | 'builtIn' | 'updatedAt'>,
): Promise<DeviceTemplate> {
  const body = await apiJson<{ ok: boolean; template?: DeviceTemplate; error?: string }>(
    `/api/templates/${enc(id)}`,
    jsonPut(payload),
    '更新设备模板失败',
  );
  if (!body.ok || !body.template) {
    throw new ApiError(body.error ?? '更新设备模板失败', 400);
  }
  return body.template;
}

export async function deleteTemplate(id: string): Promise<void> {
  await apiVoid(`/api/templates/${enc(id)}`, { method: 'DELETE' }, '删除设备模板失败');
}

export async function saveChannelAsTemplate(
  channelId: string,
  meta: { name?: string; vendor?: string; model?: string; category?: string; description?: string },
): Promise<DeviceTemplate> {
  const body = await apiJson<{ ok: boolean; template?: DeviceTemplate; error?: string }>(
    `/api/channels/${enc(channelId)}/save-template`,
    jsonPost(meta),
    '保存通道为设备模板失败',
  );
  if (!body.ok || !body.template) {
    throw new ApiError(body.error ?? '保存通道为设备模板失败', 400);
  }
  return body.template;
}

export async function applyTemplate(templateId: string, req: ApplyTemplateRequest): Promise<ApplyTemplateResponse> {
  const body = await apiJson<ApplyTemplateResponse & { error?: string }>(
    `/api/templates/${enc(templateId)}/apply`,
    jsonPost(req),
    '套用设备模板失败',
  );
  if (!body.ok) {
    throw new ApiError(body.error ?? '套用设备模板失败', 400);
  }
  return body;
}

export const createTag = (tag: Omit<GatewayTag, 'id'>): Promise<GatewayTag> =>
  apiJson<GatewayTag>('/api/tags', jsonPost(tag), '创建位号失败');

export const updateTag = (id: string, patch: Partial<GatewayTag>): Promise<GatewayTag> =>
  apiJson<GatewayTag>(`/api/tags/${enc(id)}`, jsonPut(patch), '更新位号失败');

export const deleteTag = (id: string): Promise<void> =>
  apiVoid(`/api/tags/${enc(id)}`, { method: 'DELETE' }, '删除位号失败');

// ===== 认证（PRD FR-M10-02）=====

export async function login(username: string, password: string): Promise<{ token: string; user: ConsoleUser; mustChangePassword?: boolean }> {
  const res = await fetch(gatewayUrl('/api/auth/login'), {
    method: 'POST',
    headers: { 'content-type': 'application/json' },
    body: JSON.stringify({ username, password }),
  });
  const body = (await res.json().catch(() => ({}))) as { token?: string; user?: ConsoleUser; mustChangePassword?: boolean; error?: string };
  if (!res.ok || !body.token || !body.user) throw new ApiError(body.error ?? '登录失败', res.status);
  setToken(body.token);
  return { token: body.token, user: body.user, mustChangePassword: body.mustChangePassword };
}

export async function fetchMe(): Promise<(ConsoleUser & { mustChangePassword?: boolean }) | null> {
  if (!getToken()) return null;
  const res = await apiFetch('/api/auth/me');
  if (!res.ok) {
    setToken(null);
    return null;
  }
  return (await res.json()) as ConsoleUser & { mustChangePassword?: boolean };
}

export async function logout(): Promise<void> {
  try {
    await apiFetch('/api/auth/logout', { method: 'POST' });
  } finally {
    setToken(null);
  }
}

// ===== 用户与会话管理（admin）=====

export interface ManagedUser {
  id: string;
  username: string;
  role: ConsoleRole;
  createdAt?: number;
  updatedAt?: number;
  mustChangePassword?: boolean;
  disabled?: boolean;
}

export interface ActiveSession {
  id: string;
  userId: string;
  username: string;
  createdAt: number;
  expiresAt: number;
  lastSeenAt: number;
  clientIp: string;
  userAgent: string;
  current: boolean;
}

export const fetchUsers = (): Promise<ManagedUser[]> =>
  apiJson<ManagedUser[]>('/api/users', undefined, '加载用户列表失败');

export const createUser = (username: string, password: string, role: ConsoleRole): Promise<ManagedUser> =>
  apiJson<ManagedUser>('/api/users', jsonPost({ username, password, role }), '创建用户失败');

export async function updateUser(id: string, patch: { password?: string; role?: ConsoleRole; disabled?: boolean }): Promise<Response> {
  return apiFetch(`/api/users/${enc(id)}`, jsonPut(patch));
}

export async function unlockUser(id: string): Promise<Response> {
  return apiFetch(`/api/users/${enc(id)}/unlock`, { method: 'POST' });
}

export async function deleteUser(id: string): Promise<Response> {
  return apiFetch(`/api/users/${enc(id)}`, { method: 'DELETE' });
}

export const fetchSessions = (): Promise<ActiveSession[]> =>
  apiJson<ActiveSession[]>('/api/auth/sessions', undefined, '加载活跃会话失败');

export const revokeSession = (sessionId: string): Promise<void> =>
  apiVoid(`/api/auth/sessions/${enc(sessionId)}`, { method: 'DELETE' }, '踢出在线会话失败');

// ===== 配置版本历史与回滚 =====

export interface ConfigVersion {
  version: number;
  savedAt: string;
  actor: string;
  sha256: string;
}

export async function fetchConfigVersions(limit = 50): Promise<ConfigVersion[]> {
  const body = await apiJson<{ ok?: boolean; versions?: ConfigVersion[] }>(
    `/api/config/versions?limit=${enc(limit)}`,
    undefined,
    '加载配置版本历史失败',
  );
  return body.versions ?? [];
}

export const rollbackConfigVersion = (
  version: number,
): Promise<{ ok: boolean; version: number; counts?: { channels: number; tags: number } }> =>
  apiJson<{ ok: boolean; version: number; counts?: { channels: number; tags: number } }>(
    `/api/config/versions/${enc(version)}/rollback`,
    { method: 'POST' },
    '配置回滚失败',
  );

// ===== 审计日志（admin）=====

export interface AuditEntry {
  ts: number;
  user: string;
  role: string;
  action: string;
  detail: string;
}

export async function fetchAudit(): Promise<AuditEntry[]> {
  const body = await apiJson<{ events?: AuditEntry[] }>('/api/audit', undefined, '加载审计日志失败');
  return body.events ?? [];
}

// ===== 告警历史（SQLite / TDengine 持久化）=====

export interface AlarmHistoryEvent {
  ts: number;
  id?: string;
  eventId: string;
  ruleId: string;
  tagId: string;
  tagName: string;
  channel: string;
  state: string;
  kind: string;
  threshold: number;
  value: number;
  message?: string;
  ack?: { user: string; ts: number; note?: string };
}

export interface AlarmHistoryResponse {
  ok: boolean;
  total: number;
  limit: number;
  offset: number;
  events: AlarmHistoryEvent[];
  error?: string;
}

export async function fetchAlarmHistory(
  filters: { tagId?: string; state?: string; start?: number; end?: number; limit?: number; offset?: number },
): Promise<AlarmHistoryResponse> {
  const params = new URLSearchParams();
  if (filters.tagId) params.set('tagId', filters.tagId);
  if (filters.state) params.set('state', filters.state);
  if (filters.start) params.set('start', String(filters.start));
  if (filters.end) params.set('end', String(filters.end));
  params.set('limit', String(filters.limit ?? 50));
  params.set('offset', String(filters.offset ?? 0));
  return apiJson<AlarmHistoryResponse>(`/api/alarms/history?${params.toString()}`, undefined, '查询告警历史失败');
}

// ===== 通道连接测试（FR-M2-04 真实握手）=====

export interface TestStep {
  label: string;
  ok: boolean;
  detail?: string;
}

export interface ChannelTestResult {
  ok: boolean;
  rttMs: number;
  latencyMs?: number;
  steps: TestStep[];
  error?: string;
  detail?: string;
}

export const testChannelConnection = (id: string): Promise<ChannelTestResult> =>
  apiJson<ChannelTestResult>(`/api/channels/${enc(id)}/test`, { method: 'POST' }, '连接测试失败');

// ===== 通知渠道（钉钉/企微/邮件/Webhook）=====

/** 读取通知配置。密钥字段恒为空，以 <key>Set 表示是否已配置。失败时抛错，调用方不得用默认值覆盖保存。 */
export const fetchNotifications = (): Promise<NotificationConfig> =>
  apiJson<NotificationConfig>('/api/notifications', undefined, '加载通知配置失败');

export const saveNotifications = (cfg: NotificationConfig): Promise<NotificationConfig> =>
  apiJson<NotificationConfig>('/api/notifications/v2', jsonPut(cfg), '保存通知配置失败');

export async function testNotificationChannel(channel: string): Promise<{ ok: boolean; error?: string }> {
  const res = await apiFetch('/api/notifications/test', jsonPost({ channel }));
  const body = (await res.json().catch(() => ({}))) as { ok?: boolean; error?: string };
  if (!res.ok) return { ok: false, error: body.error ?? `测试失败 (HTTP ${res.status})` };
  return { ok: Boolean(body.ok), error: body.error };
}

// ===== 存储任务 / 配方 / 脚本 / 调度 / 确认 =====

export interface StorageTrigger {
  mode: 'cycle' | 'deadband' | 'edge' | 'expression';
  intervalMs?: number;
  tagId?: string;
  deadband?: number;
  edge?: 'rising' | 'falling';
  /** mode === 'expression' 时的触发条件（位号按名引用，如 `温度1 > 80 && 电机运行 == true`） */
  expression?: string;
}

export interface StorageTask {
  id: string;
  name: string;
  enabled: boolean;
  tableName: string;
  /** 目标数据源 ID 列表（留空自动路由至默认数据源；支持多选双写） */
  targetSinkIds?: string[];
  targetSinkId?: string;
  batchTagId?: string;
  trigger: StorageTrigger;
  mappings: Array<{ column: string; tagId: string }>;
}

export interface RecipeItem { tagId: string; value: number | string | boolean }

export interface ScriptTrigger {
  type: 'interval' | 'tagChange' | 'manual';
  intervalMs?: number;
  tagId?: string;
}

export interface GatewayScript {
  id: string;
  name: string;
  description: string;
  code: string;
  trigger: ScriptTrigger;
  enabled: boolean;
  output?: string[];
  /** FR-M8-06 运行监控 */
  stats?: {
    runs: number;
    lastRunAt?: number;
    lastDurationMs?: number;
    errors: number;
    lastError?: string;
    consecutiveErrors: number;
    autoDisabled?: boolean;
  };
}

export interface SchedulerChannel {
  id: string;
  name: string;
  protocol: string;
  enabled: boolean;
  state: string;
  pollIntervalMs: number;
  tags: number;
  samples: number;
  rateHz: number;
  lastError?: string;
  /** FR-M2-07 通道级通讯统计 */
  tx: number;
  rx: number;
  err: number;
  timeoutRate: number;
  lastCommAt?: number;
  /** FR-M3-04 平均采集周期延迟（订阅式驱动无此值） */
  avgCycleMs?: number;
}

export interface SchedulerStats {
  uptimeSec: number;
  totalSamples: number;
  rateHz: number;
  onlineChannels: number;
  avgCycleMs?: number;
  channels: SchedulerChannel[];
}

export const fetchStorageTasks = (): Promise<StorageTask[]> =>
  apiJson<StorageTask[]>('/api/storage-tasks', undefined, '加载存储任务失败');

/** FR-M4-06 任务运行状态（/api/storage-tasks/stats，按任务 id 索引） */
export interface StorageTaskRuntime {
  writes: number;
  lastWriteAt?: number;
  errors: number;
  lastError?: string;
  ratePerMin: number;
}

export const fetchStorageTaskStats = (): Promise<Record<string, StorageTaskRuntime>> =>
  apiJson<Record<string, StorageTaskRuntime>>('/api/storage-tasks/stats', undefined, '加载存储统计失败');

export const createStorageTask = (task: Omit<StorageTask, 'id'>): Promise<StorageTask> =>
  apiJson<StorageTask>('/api/storage-tasks', jsonPost(task), '创建存储任务失败');

export const updateStorageTask = (id: string, patch: Partial<StorageTask>): Promise<StorageTask> =>
  apiJson<StorageTask>(`/api/storage-tasks/${enc(id)}`, jsonPut(patch), '更新存储任务失败');

export const deleteStorageTask = (id: string): Promise<void> =>
  apiVoid(`/api/storage-tasks/${enc(id)}`, { method: 'DELETE' }, '删除存储任务失败');

export const fetchRecipes = (): Promise<Recipe[]> =>
  apiJson<Recipe[]>('/api/recipes', undefined, '加载配方列表失败');

export const createRecipe = (recipe: Omit<Recipe, 'id' | 'updatedAt'>): Promise<Recipe> =>
  apiJson<Recipe>('/api/recipes', jsonPost(recipe), '创建配方失败');

export const updateRecipe = (id: string, patch: Partial<Recipe>): Promise<Recipe> =>
  apiJson<Recipe>(`/api/recipes/${enc(id)}`, jsonPut(patch), '保存配方失败');

export const deleteRecipe = (id: string): Promise<void> =>
  apiVoid(`/api/recipes/${enc(id)}`, { method: 'DELETE' }, '删除配方失败');

export interface DownloadResultItem { tagId: string; name?: string; value: unknown; ok: boolean; error?: string }

export const downloadRecipe = (id: string): Promise<{ ok: boolean; results: DownloadResultItem[] }> =>
  apiJson<{ ok: boolean; results: DownloadResultItem[] }>(`/api/recipes/${enc(id)}/download`, { method: 'POST' }, '下发配方失败');

/** FR-M6-04 下发记录（新→旧） */
export const fetchRecipeDownloads = (): Promise<RecipeDownloadRecord[]> =>
  apiJson<RecipeDownloadRecord[]>('/api/recipes/downloads', undefined, '加载下发记录失败');

/** FR-M6-04 复制配方 */
export const duplicateRecipe = (id: string): Promise<Recipe> =>
  apiJson<Recipe>(`/api/recipes/${enc(id)}/duplicate`, { method: 'POST' }, '复制配方失败');

/** FR-M6-04 配方导出：JSON 文件下载（含 content-disposition 文件名） */
export async function exportRecipe(id: string, fallbackName: string): Promise<void> {
  const res = await apiFetch(`/api/recipes/${enc(id)}/export`);
  if (!res.ok) throw await parseError(res, '导出配方失败');
  const blob = await res.blob();
  const m = /filename="([^"]+)"/.exec(res.headers.get('content-disposition') ?? '');
  const a = document.createElement('a');
  a.href = URL.createObjectURL(blob);
  a.download = m?.[1] ?? `${fallbackName}.recipe.json`;
  a.click();
  URL.revokeObjectURL(a.href);
}

/** FR-M6-04 配方导入：重名 409、位号匹配失败返回中文明细 */
export const importRecipe = (bundle: unknown): Promise<Recipe> =>
  apiJson<Recipe>('/api/recipes/import', jsonPost(bundle), '导入配方失败');

export const fetchScripts = (): Promise<GatewayScript[]> =>
  apiJson<GatewayScript[]>('/api/scripts', undefined, '加载脚本失败');

export const createScript = (script: Omit<GatewayScript, 'id' | 'output'>): Promise<GatewayScript> =>
  apiJson<GatewayScript>('/api/scripts', jsonPost(script), '创建脚本失败');

export const updateScript = (id: string, patch: Partial<GatewayScript>): Promise<GatewayScript> =>
  apiJson<GatewayScript>(`/api/scripts/${enc(id)}`, jsonPut(patch), '保存脚本失败');

export const deleteScript = (id: string): Promise<void> =>
  apiVoid(`/api/scripts/${enc(id)}`, { method: 'DELETE' }, '删除脚本失败');

export const runScript = (id: string): Promise<{ ok: boolean; outputs: string[]; error?: string }> =>
  apiJson<{ ok: boolean; outputs: string[]; error?: string }>(`/api/scripts/${enc(id)}/run`, { method: 'POST' }, '执行脚本失败');

export const fetchScheduler = (): Promise<SchedulerStats> =>
  apiJson<SchedulerStats>('/api/scheduler', undefined, '加载调度状态失败');

/** FR-M3-03 动态重均衡：相位错开重启全部启用通道的采集驱动 */
export const rebalanceScheduler = (): Promise<{ ok: boolean; reloaded: number }> =>
  apiJson<{ ok: boolean; reloaded: number }>('/api/scheduler/rebalance', { method: 'POST' }, '重均衡失败');

export const ackAlarm = (eventId: string, note?: string): Promise<AlarmEvent> =>
  apiJson<AlarmEvent>(`/api/alarms/events/${enc(eventId)}/ack`, jsonPost({ note }), '确认告警失败');

export async function changePassword(oldPassword: string, newPassword: string): Promise<{ ok: boolean; error?: string }> {
  const res = await apiFetch('/api/auth/change-password', jsonPost({ oldPassword, newPassword }));
  const body = (await res.json().catch(() => ({}))) as { ok?: boolean; error?: string };
  if (!res.ok) return { ok: false, error: body.error ?? `修改密码失败 (HTTP ${res.status})` };
  return { ok: Boolean(body.ok), error: body.error };
}

// ===== 报文诊断（FR-M2-20）=====

export interface CapturedFrame {
  ts: number;
  dir: 'TX' | 'RX';
  hex: string;
  bytes: number;
  note?: string;
}

export const clearChannelFrames = (channelId: string): Promise<void> =>
  apiVoid(`/api/channels/${enc(channelId)}/frames`, { method: 'DELETE' }, '清空报文失败');

export const fetchChannelFrames = (channelId: string): Promise<{ ok: boolean; frames: CapturedFrame[] }> =>
  apiJson<{ ok: boolean; frames: CapturedFrame[] }>(`/api/channels/${enc(channelId)}/frames?limit=200`, undefined, '加载报文失败');

// ===== 北向 MQTT/Sparkplug B（决策 D7）=====

export interface NorthboundConfig {
  enabled: boolean;
  url: string;
  username?: string;
  /** GET 恒为空；passwordSet 表示网关已存有口令，提交空值表示保持不变 */
  password?: string;
  passwordSet?: boolean;
  groupId: string;
  edgeNodeId: string;
  dataFlushMs: number;
  legacyCmdTopic?: boolean;
  /** 可选企业 CA 证书（PEM 内容或路径） */
  caCert?: string;
  /** 可选 mTLS 客户端证书（PEM 内容或路径） */
  clientCert?: string;
  /** 可选 mTLS 客户端私钥（只写不读，clientKeySet 表示已配置） */
  clientKey?: string;
  clientKeySet?: boolean;
  insecureSkipVerify?: boolean;
}

export interface NorthboundStatus {
  connected: boolean;
  bdSeq: number;
  seq: number;
  queued: number;
  dropped: number;
  published: number;
  lastPublishAt?: number;
  lastError?: string;
}

/** 系统级信息（FR-M9-06/07）：运行状态 / TDengine 连接 / 计数 */
export interface SystemInfo {
  name: string;
  version: string;
  startedAt: number | string;
  uptimeSec: number;
  goVersion?: string;
  node?: string;
  platform: string;
  port?: number;
  storage: { url: string; db: string; state: string; queued?: number; written?: number; dropped?: number; sinksTotal?: number; sinksOnline?: number };
  counts: { channels: number; tags: number; alarms: number; storageTasks: number; recipes: number; scripts: number; databases?: number };
}

export const fetchSystemInfo = (): Promise<SystemInfo> =>
  apiJson<SystemInfo>('/api/system/info', undefined, '加载系统信息失败');

export async function testDbConnection(): Promise<{ ok: boolean; version?: string; latencyMs?: number; error?: string }> {
  const res = await apiFetch('/api/system/db-test', { method: 'POST' });
  const body = (await res.json().catch(() => ({}))) as { ok?: boolean; version?: string; latencyMs?: number; error?: string };
  if (!res.ok) return { ok: false, error: body.error ?? `数据库连接测试失败 (HTTP ${res.status})` };
  return { ok: Boolean(body.ok), version: body.version, latencyMs: body.latencyMs, error: body.error };
}

export async function initDb(): Promise<{ ok: boolean; code?: number; error?: string }> {
  const res = await apiFetch('/api/system/db-init', { method: 'POST' });
  const body = (await res.json().catch(() => ({}))) as { ok?: boolean; code?: number; error?: string };
  if (!res.ok) return { ok: false, error: body.error ?? `数据库初始化失败 (HTTP ${res.status})` };
  return { ok: Boolean(body.ok), code: body.code, error: body.error };
}

/** B6 全量配置备份下载（admin） */
export async function downloadConfigBackup(): Promise<void> {
  const res = await apiFetch('/api/system/config-backup');
  if (!res.ok) throw await parseError(res, '导出配置备份失败');
  const blob = await res.blob();
  const a = document.createElement('a');
  a.href = URL.createObjectURL(blob);
  a.download = `factorybridge-config-${new Date().toISOString().slice(0, 10)}.json`;
  a.click();
  URL.revokeObjectURL(a.href);
}

/** B6 全量配置恢复（admin）：整体替换并同步引擎 */
export async function restoreConfigBackup(
  bundle: unknown,
): Promise<{ counts?: { channels: number; tags: number }; secretsMissing?: string[] }> {
  const body = await apiJson<{
    ok?: boolean;
    error?: string;
    counts?: { channels: number; tags: number };
    secretsMissing?: string[];
  }>('/api/system/config-restore', jsonPost(bundle), '恢复配置失败');
  if (body.ok !== true) throw new ApiError(body.error ?? '恢复配置失败', 500);
  return body;
}

export const factoryReset = async (purgeStorage = false): Promise<Response> =>
  apiFetch('/api/system/factory-reset', jsonPost({ confirm: 'RESET', purgeStorage }));

export const fetchNorthbound = (): Promise<{ config: NorthboundConfig; status: NorthboundStatus }> =>
  apiJson<{ config: NorthboundConfig; status: NorthboundStatus }>('/api/northbound', undefined, '加载北向配置失败');

export const saveNorthbound = (config: NorthboundConfig): Promise<{ config: NorthboundConfig; status: NorthboundStatus }> =>
  apiJson<{ config: NorthboundConfig; status: NorthboundStatus }>('/api/northbound', jsonPut(config), '保存北向配置失败');

export const rebirthNorthbound = (): Promise<void> =>
  apiVoid('/api/northbound/rebirth', { method: 'POST' }, '发送 Rebirth 失败');

// ===== 多时序库管理（Multi-TSDB Stage 1）=====

export interface DatabaseCapabilities {
  read: boolean;
  snapshots: boolean;
  alarms: boolean;
  retention: boolean;
  schemaInspect: boolean;
  queryExplorer: boolean;
  purge: boolean;
}

export interface DatabaseParamField {
  key: string;
  label: string;
  labelEn: string;
  type: 'text' | 'url' | 'password' | 'number' | 'select';
  required?: boolean;
  secret?: boolean;
  placeholder?: string;
  defaultValue?: string | number;
  options?: string[];
  helpText?: string;
  helpTextEn?: string;
}

export interface DatabaseQueryTemplate {
  label: string;
  labelEn: string;
  query: string;
}

export interface DatabaseDriverDescriptor {
  kind: string;
  displayName: string;
  category: 'tsdb' | 'embedded' | 'relational';
  description: string;
  descriptionEn: string;
  targetLabel: string;
  targetLabelEn: string;
  queryLanguage?: string;
  queryTemplates?: DatabaseQueryTemplate[];
  available: boolean;
  stageHint?: string;
  capabilities: DatabaseCapabilities;
  fields: DatabaseParamField[];
  defaultParams: Record<string, unknown>;
}

export interface DatabaseRoutingPolicy {
  mode: 'all' | 'channels' | 'rules_only' | 'disabled';
  channelIds?: string[];
  writeAlarms: boolean;
  isPrimaryReader: boolean;
}

export interface DatabaseSinkStatus {
  id: string;
  name: string;
  driver: string;
  source: 'config' | 'env' | 'builtin';
  enabled: boolean;
  readOnly?: boolean;
  state: 'online' | 'offline' | 'disabled' | 'degraded';
  endpoint?: string;
  database?: string;
  isPrimaryReader: boolean;
  routingMode: string;
  writeAlarms: boolean;
  capabilities: DatabaseCapabilities;
  queued: number;
  alarmQueued: number;
  maxQueue: number;
  written: number;
  dropped: number;
  writeRatePerMin: number;
  lastFlushAt?: number;
  lastFlushLatencyMs?: number;
  error?: string;
}

export interface DatabaseSink {
  id: string;
  name: string;
  driver: string;
  enabled: boolean;
  source: 'config' | 'env' | 'builtin';
  readOnly?: boolean;
  maxQueue: number;
  params: Record<string, unknown>;
  routing: DatabaseRoutingPolicy;
  status: DatabaseSinkStatus;
}

export interface DatabaseSummary {
  total: number;
  external: number;
  enabled: number;
  online: number;
  totalQueued: number;
  totalWritten: number;
  totalDropped: number;
  primaryReaderId: string;
}

export interface DatabaseListResponse {
  ok: boolean;
  sinks: DatabaseSink[];
  summary: DatabaseSummary;
}

export interface DatabaseTestStep {
  name: string;
  label: string;
  ok: boolean;
  latencyMs: number;
  detail?: string;
}

export interface DatabaseTestReport {
  ok: boolean;
  latencyMs: number;
  version?: string;
  error?: string;
  steps: DatabaseTestStep[];
}

export interface DatabaseTableInfo {
  name: string;
  kind: string;
  rows: number;
  subtables?: number;
  extra?: string;
}

export interface DatabaseSchemaOverview {
  database: string;
  engine: string;
  version?: string;
  retentionDays?: number;
  sizeBytes?: number;
  tableCount: number;
  subtableCount?: number;
  tables: DatabaseTableInfo[];
  note?: string;
}

export interface DatabaseOutboxPreviewItem {
  id: number;
  tagId: string;
  tagName: string;
  channel: string;
  dataType: string;
  value: number;
  quality: string;
  strVal?: string;
  ts: number;
}

export interface DatabaseOutboxSnapshot {
  sinkId: string;
  queued: number;
  alarmQueued: number;
  maxQueue: number;
  written: number;
  dropped: number;
  lastFlushAt?: number;
  lastFlushLatencyMs?: number;
  lastError?: string;
  preview: DatabaseOutboxPreviewItem[];
}

export interface DatabaseSinkInput {
  id?: string;
  name: string;
  driver: string;
  enabled: boolean;
  maxQueue?: number;
  params: Record<string, unknown>;
  routing: DatabaseRoutingPolicy;
}

export async function fetchDatabaseDrivers(): Promise<DatabaseDriverDescriptor[]> {
  const body = await apiJson<{ ok: boolean; drivers: DatabaseDriverDescriptor[] }>(
    '/api/databases/drivers',
    undefined,
    '加载数据库驱动目录失败',
  );
  return body.drivers ?? [];
}

export const fetchDatabases = (): Promise<DatabaseListResponse> =>
  apiJson<DatabaseListResponse>('/api/databases', undefined, '加载数据库列表失败');

export const createDatabase = (input: DatabaseSinkInput): Promise<DatabaseSink> =>
  apiJson<DatabaseSink>('/api/databases', jsonPost(input), '创建数据源失败');

export const updateDatabase = (id: string, patch: Partial<DatabaseSinkInput>): Promise<DatabaseSink> =>
  apiJson<DatabaseSink>(`/api/databases/${enc(id)}`, jsonPut(patch), '更新数据源失败');

export const deleteDatabase = (id: string, opts?: { force?: boolean; purgeOutbox?: boolean }): Promise<void> => {
  const params = new URLSearchParams();
  if (opts?.force) params.set('force', '1');
  if (opts?.purgeOutbox) params.set('purgeOutbox', '1');
  const q = params.toString();
  return apiVoid(`/api/databases/${enc(id)}${q ? `?${q}` : ''}`, { method: 'DELETE' }, '删除数据源失败');
};

export const testDatabaseAdHoc = (input: DatabaseSinkInput): Promise<{ ok: boolean; report: DatabaseTestReport }> =>
  apiJson<{ ok: boolean; report: DatabaseTestReport }>('/api/databases/test', jsonPost(input), '连通性测试失败');

export const testDatabaseById = (id: string): Promise<{ ok: boolean; report: DatabaseTestReport }> =>
  apiJson<{ ok: boolean; report: DatabaseTestReport }>(`/api/databases/${enc(id)}/test`, { method: 'POST' }, '连通性测试失败');

export const initDatabaseById = (id: string): Promise<{ ok: boolean }> =>
  apiJson<{ ok: boolean }>(`/api/databases/${enc(id)}/init`, { method: 'POST' }, '初始化库表失败');

export async function fetchDatabaseSchema(id: string): Promise<DatabaseSchemaOverview> {
  const body = await apiJson<{ ok: boolean; schema: DatabaseSchemaOverview }>(
    `/api/databases/${enc(id)}/schema`,
    undefined,
    '获取库表结构失败',
  );
  return body.schema;
}

export const updateDatabaseRetention = (id: string, keepDays: number): Promise<{ ok: boolean; keepDays: number }> =>
  apiJson<{ ok: boolean; keepDays: number }>(`/api/databases/${enc(id)}/retention`, jsonPut({ keepDays }), '更新数据留存策略失败');

export async function fetchDatabaseOutbox(id: string, limit = 50): Promise<DatabaseOutboxSnapshot> {
  const body = await apiJson<{ ok: boolean; outbox: DatabaseOutboxSnapshot }>(
    `/api/databases/${enc(id)}/outbox?limit=${enc(limit)}`,
    undefined,
    '获取离线队列状态失败',
  );
  return body.outbox;
}

export const flushDatabaseOutbox = (id: string): Promise<{ ok: boolean; outbox: DatabaseOutboxSnapshot }> =>
  apiJson<{ ok: boolean; outbox: DatabaseOutboxSnapshot }>(`/api/databases/${enc(id)}/outbox/flush`, { method: 'POST' }, '手动补传失败');

export const purgeDatabaseOutbox = (id: string): Promise<{ ok: boolean; purged: number }> =>
  apiJson<{ ok: boolean; purged: number }>(`/api/databases/${enc(id)}/outbox/purge`, jsonPost({ confirm: 'PURGE' }), '清空积压队列失败');

export interface DatabaseQueryResult {
  columns: string[];
  rows: unknown[][];
  rowCount: number;
  truncated: boolean;
  durationMs: number;
}

export async function executeDatabaseQuery(
  id: string,
  query: string,
  maxRows = 100,
): Promise<DatabaseQueryResult> {
  const body = await apiJson<{ ok: boolean; result: DatabaseQueryResult; error?: string }>(
    `/api/databases/${enc(id)}/query`,
    jsonPost({ query, maxRows }),
    '只读查询失败',
  );
  return body.result;
}

// ===== MCP (Model Context Protocol) & Agent API Keys =====

export interface MCPConfig {
  enabled: boolean;
  allowWriteTools: boolean;
  requireEngBounds: boolean;
  writableChannelIds: string[];
  writableTagIds: string[];
}

export interface MCPToolSummary {
  name: string;
  description: string;
  minRole: 'viewer' | 'operator' | 'engineer' | 'admin' | string;
  isWrite: boolean;
}

export interface MCPConfigResponse {
  ok: boolean;
  config: MCPConfig;
  endpointPath: string;
  protocolVersion: string;
  toolCounts: {
    readOnly: number;
    write: number;
    total: number;
  };
  tools: MCPToolSummary[];
}

export type AgentKeyRole = 'viewer' | 'operator' | 'engineer';

export interface AgentAPIKey {
  id: string;
  name: string;
  prefix: string;
  role: AgentKeyRole;
  createdAt: number;
  createdBy: string;
  expiresAt?: number;
  lastUsedAt?: number;
}

export interface CreateAgentAPIKeyRequest {
  name: string;
  role: AgentKeyRole;
  expiresInDays?: number;
}

export interface CreateAgentAPIKeyResponse {
  ok: boolean;
  key: AgentAPIKey;
  plaintextKey: string;
}

export const fetchMCPConfig = (): Promise<MCPConfigResponse> =>
  apiJson<MCPConfigResponse>('/api/mcp/config', undefined, '加载 MCP 配置失败');

export const updateMCPConfig = (patch: Partial<MCPConfig>): Promise<{ ok: boolean; config: MCPConfig }> =>
  apiJson<{ ok: boolean; config: MCPConfig }>('/api/mcp/config', jsonPut(patch), '保存 MCP 配置失败');

export async function fetchMCPKeys(): Promise<AgentAPIKey[]> {
  const body = await apiJson<{ ok: boolean; keys: AgentAPIKey[] }>('/api/mcp/keys', undefined, '加载 Agent API Key 列表失败');
  return body.keys ?? [];
}

export const createMCPKey = (req: CreateAgentAPIKeyRequest): Promise<CreateAgentAPIKeyResponse> =>
  apiJson<CreateAgentAPIKeyResponse>('/api/mcp/keys', jsonPost(req), '签发 Agent API Key 失败');

export const deleteMCPKey = (id: string): Promise<void> =>
  apiVoid(`/api/mcp/keys/${enc(id)}`, { method: 'DELETE' }, '吊销 Agent API Key 失败');
