import React, { useCallback, useEffect, useMemo, useState } from 'react';
import {
  Bot, Check, Copy, KeyRound, Loader2, Plus, RefreshCw, Save, ShieldAlert,
  ShieldCheck, Terminal, Trash2, Wrench,
} from 'lucide-react';
import {
  createMCPKey, deleteMCPKey, fetchConfig, fetchMCPConfig, fetchMCPKeys, updateMCPConfig,
  type AgentAPIKey, type AgentKeyRole, type MCPConfig, type MCPConfigResponse,
} from '../api';
import type { Channel } from '../shared';
import { ROLE_MIN_HINT, useAuth } from '../auth';
import { useI18n } from '../i18n';
import { toast } from '../components/Toast';
import { confirmDialog } from '../components/confirm';

export default function McpSettingsSection() {
  const { can } = useAuth();
  const canAdmin = can('admin');
  const { t } = useI18n();

  const [loading, setLoading] = useState(true);
  const [meta, setMeta] = useState<MCPConfigResponse | null>(null);
  const [draft, setDraft] = useState<MCPConfig>({
    enabled: true,
    allowWriteTools: false,
    requireEngBounds: true,
    writableChannelIds: [],
    writableTagIds: [],
  });
  const [tagIdsText, setTagIdsText] = useState('');
  const [savingPolicy, setSavingPolicy] = useState(false);

  const [channels, setChannels] = useState<Channel[]>([]);
  const [keys, setKeys] = useState<AgentAPIKey[]>([]);
  const [keysLoading, setKeysLoading] = useState(false);

  // Create key form
  const [newKeyName, setNewKeyName] = useState('');
  const [newKeyRole, setNewKeyRole] = useState<AgentKeyRole>('viewer');
  const [newKeyDays, setNewKeyDays] = useState<number>(90);
  const [issuingKey, setIssuingKey] = useState(false);
  const [revealedKey, setRevealedKey] = useState<{ name: string; role: AgentKeyRole; secret: string } | null>(null);

  // Client setup snippet state
  const [snippetTab, setSnippetTab] = useState<'http' | 'stdio'>('http');
  const [copiedId, setCopiedId] = useState<string | null>(null);
  const [toolFilter, setToolFilter] = useState<'all' | 'read' | 'write'>('all');

  const loadAll = useCallback(async () => {
    setLoading(true);
    try {
      const [cfgRes, fullCfg] = await Promise.all([
        fetchMCPConfig(),
        fetchConfig().catch(() => null),
      ]);
      setMeta(cfgRes);
      setDraft(cfgRes.config);
      setTagIdsText((cfgRes.config.writableTagIds ?? []).join(', '));
      if (fullCfg?.channels) {
        setChannels(fullCfg.channels);
      }
      if (canAdmin) {
        setKeysLoading(true);
        try {
          setKeys(await fetchMCPKeys());
        } finally {
          setKeysLoading(false);
        }
      }
    } catch (e) {
      toast(e instanceof Error ? e.message : String(e), false);
    } finally {
      setLoading(false);
    }
  }, [canAdmin]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  const endpointUrl = useMemo(() => {
    const path = meta?.endpointPath || '/mcp';
    if (typeof window !== 'undefined' && window.location?.origin) {
      return `${window.location.origin}${path}`;
    }
    return `http://127.0.0.1:18080${path}`;
  }, [meta?.endpointPath]);

  const copyText = async (id: string, text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      setCopiedId(id);
      toast(t('sys.mcp.copied'));
      setTimeout(() => setCopiedId((cur) => (cur === id ? null : cur)), 1800);
    } catch {
      toast('Clipboard unavailable', false);
    }
  };

  const toggleWritableChannel = (chId: string) => {
    setDraft((prev) => {
      const exists = prev.writableChannelIds.includes(chId);
      return {
        ...prev,
        writableChannelIds: exists
          ? prev.writableChannelIds.filter((id) => id !== chId)
          : [...prev.writableChannelIds, chId],
      };
    });
  };

  const handleSavePolicy = async () => {
    if (!canAdmin) return;
    setSavingPolicy(true);
    try {
      const parsedTagIds = tagIdsText
        .split(/[\s,]+/)
        .map((s) => s.trim())
        .filter(Boolean);
      const res = await updateMCPConfig({
        enabled: draft.enabled,
        allowWriteTools: draft.allowWriteTools,
        requireEngBounds: draft.requireEngBounds,
        writableChannelIds: draft.writableChannelIds,
        writableTagIds: parsedTagIds,
      });
      setDraft(res.config);
      setTagIdsText((res.config.writableTagIds ?? []).join(', '));
      setMeta((prev) => (prev ? { ...prev, config: res.config } : prev));
      toast(t('sys.mcp.policySaved'));
    } catch (e) {
      toast(e instanceof Error ? e.message : String(e), false);
    } finally {
      setSavingPolicy(false);
    }
  };

  const handleIssueKey = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!canAdmin || !newKeyName.trim()) return;
    setIssuingKey(true);
    try {
      const res = await createMCPKey({
        name: newKeyName.trim(),
        role: newKeyRole,
        expiresInDays: newKeyDays,
      });
      setRevealedKey({ name: res.key.name, role: res.key.role, secret: res.plaintextKey });
      setNewKeyName('');
      setKeys((prev) => [res.key, ...prev]);
      toast(t('sys.mcp.keyIssuedToast'));
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err), false);
    } finally {
      setIssuingKey(false);
    }
  };

  const handleRevokeKey = async (k: AgentAPIKey) => {
    const ok = await confirmDialog({
      title: `确认吊销 Agent API Key "${k.name}" (${k.prefix}…)？吊销后使用该密钥的外部 Agent 将立即断开。`,
      danger: true,
      confirmText: t('sys.mcp.keyRevoke'),
    });
    if (!ok) return;
    try {
      await deleteMCPKey(k.id);
      setKeys((prev) => prev.filter((item) => item.id !== k.id));
      toast(t('sys.mcp.keyRevoked', { name: k.name }));
    } catch (err) {
      toast(err instanceof Error ? err.message : String(err), false);
    }
  };

  const tokenPlaceholder = revealedKey?.secret || '<YOUR_AGENT_API_KEY>';

  const httpSnippet = useMemo(
    () => JSON.stringify({
      mcpServers: {
        factorybridge: {
          url: endpointUrl,
          headers: {
            Authorization: `Bearer ${tokenPlaceholder}`,
          },
        },
      },
    }, null, 2),
    [endpointUrl, tokenPlaceholder],
  );

  const stdioSnippet = useMemo(
    () => JSON.stringify({
      mcpServers: {
        factorybridge: {
          command: 'factorybridge',
          args: ['mcp', '--url', endpointUrl],
          env: {
            FB_MCP_TOKEN: tokenPlaceholder,
          },
        },
      },
    }, null, 2),
    [endpointUrl, tokenPlaceholder],
  );

  const filteredTools = useMemo(() => {
    const all = meta?.tools ?? [];
    if (toolFilter === 'read') return all.filter((item) => !item.isWrite);
    if (toolFilter === 'write') return all.filter((item) => item.isWrite);
    return all;
  }, [meta?.tools, toolFilter]);

  const roleBadgeCls = (role: string) => {
    if (role === 'engineer') return 'bg-indigo-50 text-indigo-700 border-indigo-200 dark:bg-indigo-950/60 dark:text-indigo-300 dark:border-indigo-800';
    if (role === 'operator') return 'bg-amber-50 text-amber-700 border-amber-200 dark:bg-amber-950/60 dark:text-amber-300 dark:border-amber-800';
    return 'bg-emerald-50 text-emerald-700 border-emerald-200 dark:bg-emerald-950/60 dark:text-emerald-300 dark:border-emerald-800';
  };

  if (loading) {
    return (
      <div className="bg-white rounded-xl border border-slate-200 p-10 flex items-center justify-center text-sm text-slate-500 gap-2">
        <Loader2 className="w-4 h-4 animate-spin text-indigo-600" />
        Loading MCP configuration…
      </div>
    );
  }

  const activeConfig = meta?.config ?? draft;

  return (
    <div className="space-y-6">
      {/* Top 2-column row: Security Policy & Quick Client Setup */}
      <div className="grid grid-cols-1 xl:grid-cols-2 gap-6">
        {/* Left: MCP Server & Industrial Safety Guardrails */}
        <div className="bg-white rounded-xl border border-slate-200 shadow-sm overflow-hidden flex flex-col">
          <div className="px-6 py-4 border-b border-slate-100 flex items-center justify-between bg-slate-50">
            <div className="flex items-center gap-3">
              <div className="p-2 bg-indigo-100 text-indigo-600 rounded-lg">
                <Bot className="w-5 h-5" />
              </div>
              <div>
                <h3 className="font-bold text-slate-800">{t('sys.mcp.title')}</h3>
                <p className="text-xs text-slate-500 mt-0.5">
                  MCP {meta?.protocolVersion || '2025-03-26'} · Streamable HTTP + stdio
                </p>
              </div>
            </div>
            <span
              className={`flex items-center gap-1.5 text-xs font-semibold px-2.5 py-1 rounded-full border ${
                !activeConfig.enabled
                  ? 'text-slate-600 bg-slate-100 border-slate-200'
                  : activeConfig.allowWriteTools
                    ? 'text-amber-700 bg-amber-50 border-amber-200'
                    : 'text-emerald-700 bg-emerald-50 border-emerald-200'
              }`}
            >
              <span
                className={`w-1.5 h-1.5 rounded-full ${
                  !activeConfig.enabled
                    ? 'bg-slate-400'
                    : activeConfig.allowWriteTools
                      ? 'bg-amber-500 animate-pulse'
                      : 'bg-emerald-500 animate-pulse'
                }`}
              />
              {!activeConfig.enabled
                ? t('sys.mcp.statusDisabled')
                : activeConfig.allowWriteTools
                  ? t('sys.mcp.statusWriteEnabled')
                  : t('sys.mcp.statusReadOnly')}
            </span>
          </div>

          <div className="p-6 space-y-4 flex-1">
            <p className="text-xs text-slate-500 leading-relaxed">{t('sys.mcp.subtitle')}</p>

            {/* Endpoint URL */}
            <div>
              <div className="text-[11px] font-bold text-slate-500 uppercase tracking-wider mb-1.5">
                {t('sys.mcp.endpointLabel')}
              </div>
              <div className="flex items-center gap-2">
                <code
                  data-testid="mcp-endpoint-url"
                  className="flex-1 px-3 py-2 bg-slate-50 border border-slate-200 rounded-md font-mono text-xs text-slate-800 truncate"
                >
                  {endpointUrl}
                </code>
                <button
                  type="button"
                  onClick={() => void copyText('endpoint', endpointUrl)}
                  className="inline-flex items-center gap-1.5 px-3 py-2 text-xs font-semibold text-slate-700 bg-white border border-slate-300 rounded-md hover:bg-slate-50 shrink-0"
                >
                  {copiedId === 'endpoint' ? <Check className="w-3.5 h-3.5 text-emerald-600" /> : <Copy className="w-3.5 h-3.5" />}
                  {t('sys.mcp.copy')}
                </button>
              </div>
            </div>

            {/* Toggle 1: Enable MCP */}
            <label className="flex items-start gap-3 p-3 rounded-lg border border-slate-200 bg-slate-50/70 cursor-pointer">
              <input
                type="checkbox"
                checked={draft.enabled}
                disabled={!canAdmin}
                onChange={(e) => setDraft((prev) => ({ ...prev, enabled: e.target.checked }))}
                className="mt-0.5 rounded border-slate-300 text-indigo-600 focus:ring-indigo-500"
              />
              <div className="text-xs">
                <div className="font-bold text-slate-800">{t('sys.mcp.enableSwitch')}</div>
                <div className="text-slate-500 mt-0.5">{t('sys.mcp.enableHint')}</div>
              </div>
            </label>

            {/* Toggle 2: Allow Controlled Write Tools */}
            <label className="flex items-start gap-3 p-3 rounded-lg border border-amber-200 bg-amber-50/50 dark:border-amber-800/70 dark:bg-amber-950/30 cursor-pointer">
              <input
                type="checkbox"
                data-testid="mcp-allow-write-checkbox"
                checked={draft.allowWriteTools}
                disabled={!canAdmin}
                onChange={(e) => setDraft((prev) => ({ ...prev, allowWriteTools: e.target.checked }))}
                className="mt-0.5 rounded border-amber-400 text-amber-600 focus:ring-amber-500"
              />
              <div className="text-xs">
                <div className="font-bold text-amber-900 dark:text-amber-200 flex items-center gap-1.5">
                  <ShieldAlert className="w-3.5 h-3.5 text-amber-600 dark:text-amber-400 shrink-0" />
                  {t('sys.mcp.writeSwitch')}
                </div>
                <div className="text-amber-800/80 dark:text-amber-300/80 mt-0.5 leading-relaxed">{t('sys.mcp.writeWarn')}</div>
              </div>
            </label>

            {/* Guardrails shown when write tools are enabled */}
            {draft.allowWriteTools && (
              <div className="space-y-3 pl-3 border-l-2 border-amber-300">
                <label className="flex items-start gap-2.5 text-xs cursor-pointer">
                  <input
                    type="checkbox"
                    checked={draft.requireEngBounds}
                    disabled={!canAdmin}
                    onChange={(e) => setDraft((prev) => ({ ...prev, requireEngBounds: e.target.checked }))}
                    className="mt-0.5 rounded border-slate-300 text-indigo-600"
                  />
                  <div>
                    <div className="font-bold text-slate-800">{t('sys.mcp.boundsSwitch')}</div>
                    <div className="text-slate-500">{t('sys.mcp.boundsHint')}</div>
                  </div>
                </label>

                {channels.length > 0 && (
                  <div>
                    <div className="text-[11px] font-bold text-slate-600 mb-1.5">{t('sys.mcp.allowlistChannels')}</div>
                    <div className="flex flex-wrap gap-1.5">
                      {channels.map((ch) => {
                        const selected = draft.writableChannelIds.includes(ch.id);
                        return (
                          <button
                            key={ch.id}
                            type="button"
                            disabled={!canAdmin}
                            onClick={() => toggleWritableChannel(ch.id)}
                            className={`px-2 py-1 text-[11px] font-semibold rounded border transition-colors ${
                              selected
                                ? 'bg-indigo-600 text-white border-indigo-600'
                                : 'bg-white text-slate-600 border-slate-300 hover:bg-slate-50'
                            }`}
                          >
                            {ch.name}
                          </button>
                        );
                      })}
                    </div>
                  </div>
                )}

                <div>
                  <label className="block text-[11px] font-bold text-slate-600 mb-1">
                    {t('sys.mcp.allowlistTags')}
                  </label>
                  <input
                    type="text"
                    value={tagIdsText}
                    disabled={!canAdmin}
                    onChange={(e) => setTagIdsText(e.target.value)}
                    placeholder="tag-1, tag-2"
                    className="w-full px-3 py-1.5 text-xs font-mono border border-slate-300 rounded-md focus:ring-2 focus:ring-indigo-500"
                  />
                </div>
              </div>
            )}

            <div className="pt-2 flex items-center justify-between border-t border-slate-100">
              <div className="text-xs text-slate-500 flex items-center gap-1.5">
                <ShieldCheck className="w-4 h-4 text-emerald-600" />
                <span>
                  {meta?.toolCounts.readOnly ?? 13} {t('sys.mcp.toolReadBadge')} · {meta?.toolCounts.write ?? 3} Write
                </span>
              </div>
              <button
                type="button"
                data-testid="mcp-save-policy-btn"
                disabled={!canAdmin || savingPolicy}
                title={!canAdmin ? ROLE_MIN_HINT.admin : undefined}
                onClick={() => void handleSavePolicy()}
                className="inline-flex items-center gap-1.5 px-3.5 py-2 text-xs font-bold text-white bg-indigo-600 rounded-md hover:bg-indigo-700 disabled:opacity-50"
              >
                {savingPolicy ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Save className="w-3.5 h-3.5" />}
                {t('sys.mcp.savePolicy')}
              </button>
            </div>
          </div>
        </div>

        {/* Right: One-Click Client Integration Snippets */}
        <div className="bg-white rounded-xl border border-slate-200 shadow-sm overflow-hidden flex flex-col">
          <div className="px-6 py-4 border-b border-slate-100 flex items-center justify-between bg-slate-50">
            <div className="flex items-center gap-3">
              <div className="p-2 bg-emerald-100 text-emerald-600 rounded-lg">
                <Terminal className="w-5 h-5" />
              </div>
              <h3 className="font-bold text-slate-800">{t('sys.mcp.snippetTitle')}</h3>
            </div>
            <button
              type="button"
              onClick={() => void copyText('snippet', snippetTab === 'http' ? httpSnippet : stdioSnippet)}
              className="inline-flex items-center gap-1.5 px-3 py-1.5 text-xs font-bold text-indigo-700 bg-indigo-50 border border-indigo-200 rounded-md hover:bg-indigo-100"
            >
              {copiedId === 'snippet' ? <Check className="w-3.5 h-3.5 text-emerald-600" /> : <Copy className="w-3.5 h-3.5" />}
              {t('sys.mcp.copy')}
            </button>
          </div>

          <div className="p-6 space-y-4 flex-1 flex flex-col">
            <div className="flex gap-1.5 bg-slate-100 p-1 rounded-lg">
              <button
                type="button"
                onClick={() => setSnippetTab('http')}
                className={`flex-1 px-3 py-1.5 text-xs font-bold rounded-md transition-colors ${
                  snippetTab === 'http' ? 'bg-white text-indigo-700 shadow-sm' : 'text-slate-600 hover:text-slate-800'
                }`}
              >
                {t('sys.mcp.snippetHttp')}
              </button>
              <button
                type="button"
                onClick={() => setSnippetTab('stdio')}
                className={`flex-1 px-3 py-1.5 text-xs font-bold rounded-md transition-colors ${
                  snippetTab === 'stdio' ? 'bg-white text-indigo-700 shadow-sm' : 'text-slate-600 hover:text-slate-800'
                }`}
              >
                {t('sys.mcp.snippetStdio')}
              </button>
            </div>

            <pre
              data-testid="mcp-client-snippet"
              className="flex-1 p-4 bg-slate-900 text-slate-100 rounded-lg text-[11px] font-mono overflow-x-auto leading-relaxed"
            >
              {snippetTab === 'http' ? httpSnippet : stdioSnippet}
            </pre>

            {snippetTab === 'stdio' && (
              <p className="text-xs text-slate-500 leading-relaxed">{t('sys.mcp.snippetStdioNote')}</p>
            )}
          </div>
        </div>
      </div>

      {/* Middle Full-Width Card: Dedicated Agent API Key Management */}
      <div className="bg-white rounded-xl border border-slate-200 shadow-sm overflow-hidden">
        <div className="px-6 py-4 border-b border-slate-100 flex flex-wrap items-center justify-between gap-3 bg-slate-50">
          <div className="flex items-center gap-3">
            <div className="p-2 bg-violet-100 text-violet-600 rounded-lg">
              <KeyRound className="w-5 h-5" />
            </div>
            <div>
              <h3 className="font-bold text-slate-800">{t('sys.mcp.keysTitle')}</h3>
              <p className="text-xs text-slate-500 mt-0.5">{t('sys.mcp.keysDesc')}</p>
            </div>
          </div>
          {canAdmin && (
            <button
              type="button"
              onClick={() => void loadAll()}
              className="inline-flex items-center gap-1.5 px-2.5 py-1.5 text-xs font-bold text-slate-600 bg-white border border-slate-300 rounded-md hover:bg-slate-50"
            >
              <RefreshCw className={`w-3.5 h-3.5 ${keysLoading ? 'animate-spin' : ''}`} />
              {t('sys.audit.refresh')}
            </button>
          )}
        </div>

        <div className="p-6 space-y-5">
          {!canAdmin ? (
            <div className="p-4 rounded-lg bg-slate-50 border border-slate-200 text-xs text-slate-600">
              {t('sys.mcp.keysAdminOnly')}
            </div>
          ) : (
            <>
              {/* Create key form */}
              <form onSubmit={(e) => void handleIssueKey(e)} className="grid grid-cols-1 md:grid-cols-12 gap-3 items-center">
                <input
                  type="text"
                  data-testid="mcp-key-name-input"
                  value={newKeyName}
                  onChange={(e) => setNewKeyName(e.target.value)}
                  placeholder={t('sys.mcp.keyNamePlaceholder')}
                  maxLength={80}
                  className="md:col-span-5 px-3 py-2 text-xs border border-slate-300 rounded-md focus:ring-2 focus:ring-indigo-500"
                />
                <select
                  data-testid="mcp-key-role-select"
                  value={newKeyRole}
                  onChange={(e) => setNewKeyRole(e.target.value as AgentKeyRole)}
                  className="md:col-span-3 px-3 py-2 text-xs border border-slate-300 rounded-md bg-white focus:ring-2 focus:ring-indigo-500"
                >
                  <option value="viewer">{t('sys.mcp.keyRoleViewer')}</option>
                  <option value="operator">{t('sys.mcp.keyRoleOperator')}</option>
                  <option value="engineer">{t('sys.mcp.keyRoleEngineer')}</option>
                </select>
                <select
                  value={newKeyDays}
                  onChange={(e) => setNewKeyDays(Number(e.target.value))}
                  className="md:col-span-2 px-3 py-2 text-xs border border-slate-300 rounded-md bg-white focus:ring-2 focus:ring-indigo-500"
                >
                  <option value={0}>{t('sys.mcp.keyNeverExpire')}</option>
                  <option value={30}>{t('sys.mcp.keyDays', { d: 30 })}</option>
                  <option value={90}>{t('sys.mcp.keyDays', { d: 90 })}</option>
                  <option value={365}>{t('sys.mcp.keyDays', { d: 365 })}</option>
                </select>
                <button
                  type="submit"
                  data-testid="mcp-issue-key-btn"
                  disabled={issuingKey || !newKeyName.trim()}
                  className="md:col-span-2 inline-flex items-center justify-center gap-1.5 px-3 py-2 text-xs font-bold text-white bg-indigo-600 rounded-md hover:bg-indigo-700 disabled:opacity-50"
                >
                  {issuingKey ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Plus className="w-3.5 h-3.5" />}
                  {t('sys.mcp.keyIssue')}
                </button>
              </form>

              {/* One-time plaintext secret reveal banner */}
              {revealedKey && (
                <div
                  data-testid="mcp-revealed-key-banner"
                  className="p-4 rounded-lg border-2 border-emerald-300 bg-emerald-50 dark:border-emerald-700/80 dark:bg-emerald-950/40 space-y-2.5"
                >
                  <div className="flex items-center justify-between gap-2">
                    <div className="text-xs font-bold text-emerald-900 dark:text-emerald-200">
                      {t('sys.mcp.keyOnceTitle')} — {revealedKey.name} ({revealedKey.role})
                    </div>
                    <button
                      type="button"
                      onClick={() => setRevealedKey(null)}
                      className="text-xs font-semibold text-emerald-700 dark:text-emerald-300 hover:underline"
                    >
                      {t('sys.mcp.keyOnceClose')}
                    </button>
                  </div>
                  <div className="flex items-center gap-2">
                    <code
                      data-testid="mcp-plaintext-key"
                      className="flex-1 px-3 py-2 bg-white dark:bg-slate-900 border border-emerald-200 dark:border-emerald-800 rounded font-mono text-xs text-slate-900 dark:text-slate-100 select-all break-all"
                    >
                      {revealedKey.secret}
                    </code>
                    <button
                      type="button"
                      onClick={() => void copyText('newkey', revealedKey.secret)}
                      className="inline-flex items-center gap-1.5 px-3 py-2 text-xs font-bold text-white bg-emerald-600 rounded-md hover:bg-emerald-700 shrink-0"
                    >
                      {copiedId === 'newkey' ? <Check className="w-3.5 h-3.5" /> : <Copy className="w-3.5 h-3.5" />}
                      {t('sys.mcp.copy')}
                    </button>
                  </div>
                  <p className="text-[11px] text-emerald-800 dark:text-emerald-300/90">{t('sys.mcp.keyOnceWarn')}</p>
                </div>
              )}

              {/* Keys table */}
              {keys.length === 0 ? (
                <div className="py-8 text-center text-xs text-slate-400 border border-dashed border-slate-200 rounded-lg">
                  {t('sys.mcp.keyEmpty')}
                </div>
              ) : (
                <div className="overflow-x-auto border border-slate-200 rounded-lg">
                  <table className="w-full text-left text-xs">
                    <thead className="bg-slate-50 text-slate-500 border-b border-slate-200">
                      <tr>
                        <th className="px-4 py-2.5 font-bold">{t('sys.mcp.keyColName')}</th>
                        <th className="px-4 py-2.5 font-bold">{t('sys.mcp.keyColPrefix')}</th>
                        <th className="px-4 py-2.5 font-bold">{t('sys.mcp.keyColRole')}</th>
                        <th className="px-4 py-2.5 font-bold">{t('sys.mcp.keyColCreated')}</th>
                        <th className="px-4 py-2.5 font-bold">{t('sys.mcp.keyColLastUsed')}</th>
                        <th className="px-4 py-2.5 font-bold">{t('sys.mcp.keyColExpires')}</th>
                        <th className="px-4 py-2.5 font-bold text-right">{t('sys.mcp.keyColAction')}</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-slate-100">
                      {keys.map((k) => {
                        const expired = Boolean(k.expiresAt && Date.now() >= k.expiresAt);
                        return (
                          <tr key={k.id} className="hover:bg-slate-50/70">
                            <td className="px-4 py-2.5 font-semibold text-slate-800">{k.name}</td>
                            <td className="px-4 py-2.5">
                              <code className="px-1.5 py-0.5 bg-slate-100 border border-slate-200 rounded font-mono text-[11px] text-slate-700">
                                {k.prefix}…
                              </code>
                            </td>
                            <td className="px-4 py-2.5">
                              <span className={`px-2 py-0.5 rounded font-bold border text-[11px] ${roleBadgeCls(k.role)}`}>
                                {k.role}
                              </span>
                            </td>
                            <td className="px-4 py-2.5 text-slate-500">
                              <div>{new Date(k.createdAt).toLocaleString()}</div>
                              <div className="text-[10px] text-slate-400">by {k.createdBy}</div>
                            </td>
                            <td className="px-4 py-2.5 text-slate-500">
                              {k.lastUsedAt ? new Date(k.lastUsedAt).toLocaleString() : '—'}
                            </td>
                            <td className="px-4 py-2.5">
                              {k.expiresAt ? (
                                <span className={expired ? 'text-rose-600 font-bold' : 'text-slate-600'}>
                                  {new Date(k.expiresAt).toLocaleDateString()}
                                  {expired ? ' (Expired)' : ''}
                                </span>
                              ) : (
                                <span className="text-slate-400">{t('sys.mcp.keyNeverExpire')}</span>
                              )}
                            </td>
                            <td className="px-4 py-2.5 text-right">
                              <button
                                type="button"
                                data-testid={`mcp-revoke-key-${k.id}`}
                                onClick={() => void handleRevokeKey(k)}
                                className="inline-flex items-center gap-1 px-2.5 py-1 text-xs font-bold text-rose-600 hover:bg-rose-50 rounded border border-transparent hover:border-rose-200"
                              >
                                <Trash2 className="w-3.5 h-3.5" />
                                {t('sys.mcp.keyRevoke')}
                              </button>
                            </td>
                          </tr>
                        );
                      })}
                    </tbody>
                  </table>
                </div>
              )}
            </>
          )}
        </div>
      </div>

      {/* Bottom Full-Width Card: Registered MCP Tools Catalog */}
      <div className="bg-white rounded-xl border border-slate-200 shadow-sm overflow-hidden">
        <div className="px-6 py-4 border-b border-slate-100 flex flex-wrap items-center justify-between gap-3 bg-slate-50">
          <div className="flex items-center gap-3">
            <div className="p-2 bg-sky-100 text-sky-600 rounded-lg">
              <Wrench className="w-5 h-5" />
            </div>
            <h3 className="font-bold text-slate-800">{t('sys.mcp.toolsTitle')}</h3>
          </div>
          <div className="flex gap-1.5">
            {([
              ['all', t('sys.mcp.toolsAll', { n: meta?.toolCounts.total ?? 0 })],
              ['read', t('sys.mcp.toolsRead', { n: meta?.toolCounts.readOnly ?? 0 })],
              ['write', t('sys.mcp.toolsWrite', { n: meta?.toolCounts.write ?? 0 })],
            ] as const).map(([key, label]) => (
              <button
                key={key}
                type="button"
                onClick={() => setToolFilter(key)}
                className={`px-2.5 py-1 text-xs font-bold rounded-md border transition-colors ${
                  toolFilter === key
                    ? 'bg-indigo-600 text-white border-indigo-600'
                    : 'bg-white text-slate-600 border-slate-200 hover:bg-slate-50'
                }`}
              >
                {label}
              </button>
            ))}
          </div>
        </div>
        <div className="overflow-x-auto">
          <table className="w-full text-left text-xs">
            <tbody className="divide-y divide-slate-100">
              {filteredTools.map((tool) => (
                <tr key={tool.name} className="hover:bg-slate-50/70">
                  <td className="px-6 py-2.5 font-mono font-bold text-slate-800 whitespace-nowrap">{tool.name}</td>
                  <td className="px-4 py-2.5 whitespace-nowrap">
                    {!tool.isWrite ? (
                      <span className="px-2 py-0.5 rounded font-bold bg-emerald-50 text-emerald-700 border border-emerald-200">
                        {t('sys.mcp.toolReadBadge')}
                      </span>
                    ) : activeConfig.allowWriteTools ? (
                      <span className="px-2 py-0.5 rounded font-bold bg-amber-50 text-amber-700 border border-amber-200">
                        {t('sys.mcp.toolWriteOnBadge')}
                      </span>
                    ) : (
                      <span className="px-2 py-0.5 rounded font-bold bg-slate-100 text-slate-500 border border-slate-200">
                        {t('sys.mcp.toolWriteOffBadge')}
                      </span>
                    )}
                  </td>
                  <td className="px-4 py-2.5 whitespace-nowrap">
                    <span className={`px-2 py-0.5 rounded font-bold border ${roleBadgeCls(tool.minRole)}`}>
                      {tool.minRole}+
                    </span>
                  </td>
                  <td className="px-6 py-2.5 text-slate-600">{tool.description}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>
    </div>
  );
}
