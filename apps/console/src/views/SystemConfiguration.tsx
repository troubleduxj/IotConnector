import React, { useRef, useEffect, useState } from 'react';
import {
  Database, Globe, Wifi, Save, Play, CheckCircle2, Loader2, Users, Trash2, KeyRound, Plus,
  ScrollText, RefreshCw, Cpu, Download, Upload, RotateCcw, XCircle, History, Unlock, Ban, ShieldCheck, LogOut, ArrowRight,
} from 'lucide-react';
import {
  fetchAudit, fetchUsers, createUser, updateUser, unlockUser, deleteUser, fetchSessions, revokeSession,
  fetchConfigVersions, rollbackConfigVersion, gatewayUrl, saveNorthbound, fetchNorthbound, rebirthNorthbound,
  fetchSystemInfo, factoryReset, downloadConfigBackup, restoreConfigBackup,
  type ActiveSession, type AuditEntry, type ConfigVersion, type ConsoleUser, type ManagedUser,
  type NorthboundConfig, type NorthboundStatus, type SystemInfo,
} from '../api';
import { useI18n } from '../i18n';
import { useAuth, ROLE_MIN_HINT } from '../auth';
import { toast } from '../components/Toast';
import { confirmDialog } from '../components/confirm';
import McpSettingsSection from './McpSettingsSection';

/**
 * 系统配置（FR-M9-06/07）：全部卡片接真实数据源——
 *  WebAPI 服务状态（真实端口/端点清单/OpenAPI 下载）、TDengine 实测连接/建库、
 *  北向 MQTT/Sparkplug B（受控表单 + 队列状态）、网关基础信息（运行时长/诊断导出/恢复出厂）。
 * 无后端支撑的关系库/Redis/设备影子选项按 PRD 决策 D6/D7 收敛，不再展示假表单。
 */

export default function SystemConfiguration({ onNavigate }: { onNavigate?: (view: string) => void }) {
  const { user: me, can } = useAuth();
  const canEngineer = can('engineer');
  const canAdmin = can('admin');
  const [users, setUsers] = useState<ManagedUser[]>([]);
  const [sessions, setSessions] = useState<ActiveSession[]>([]);
  const [versions, setVersions] = useState<ConfigVersion[]>([]);
  const [versionsLoading, setVersionsLoading] = useState(false);
  const [rollbackBusy, setRollbackBusy] = useState<number | null>(null);
  const [audit, setAudit] = useState<AuditEntry[]>([]);
  const [auditFilter, setAuditFilter] = useState('');
  const [tab, setTab] = useState<'config' | 'mcp' | 'versions' | 'users' | 'audit'>('config');
  const [newUser, setNewUser] = useState({ username: '', password: '', role: 'operator' as ConsoleUser['role'] });
  const [resetTarget, setResetTarget] = useState<string | null>(null);
  const [resetPw, setResetPw] = useState('');
  const [userBusy, setUserBusy] = useState(false);
  const [northbound, setNorthbound] = useState<NorthboundConfig | null>(null);
  const [flushMsText, setFlushMsText] = useState('1000');
  const [nbStatus, setNbStatus] = useState<NorthboundStatus | null>(null);
  const [nbBusy, setNbBusy] = useState(false);
  const [sysInfo, setSysInfo] = useState<SystemInfo | null>(null);
  const [resetConfirm, setResetConfirm] = useState('');
  const [resetBusy, setResetBusy] = useState(false);
  const [resetPurge, setResetPurge] = useState(false);
  const nbLoadedRef = useRef(false);
  const { t } = useI18n();

  const reloadNorthboundForm = (): void => {
    nbLoadedRef.current = false;
    fetchNorthbound()
      .then((d) => {
        setNbStatus(d.status);
        nbLoadedRef.current = true;
        setNorthbound(d.config);
        setFlushMsText(String(d.config.dataFlushMs ?? 1000));
      })
      .catch(() => {});
  };

  const refreshUsersAndSessions = (): void => {
    if (!canAdmin) return;
    void fetchUsers().then(setUsers).catch(() => {});
    void fetchSessions().then(setSessions).catch(() => {});
  };

  const loadVersions = (): void => {
    if (!canEngineer) return;
    setVersionsLoading(true);
    fetchConfigVersions(50)
      .then(setVersions)
      .catch((e) => toast(e instanceof Error ? e.message : String(e), false))
      .finally(() => setVersionsLoading(false));
  };

  useEffect(() => {
    if (canAdmin) refreshUsersAndSessions();
    const loadNb = (): void => {
      fetchNorthbound()
        .then((d) => {
          setNbStatus(d.status);
          // 仅首次加载初始化表单，后续 5s 轮询只刷新连接/队列运行态，绝不覆盖用户未保存编辑
          if (!nbLoadedRef.current) {
            nbLoadedRef.current = true;
            setNorthbound(d.config);
            setFlushMsText(String(d.config.dataFlushMs ?? 1000));
          }
        })
        .catch(() => {});
    };
    loadNb();
    const timer = setInterval(loadNb, 5000);
    // 系统信息（真实运行状态，10s 轮询）
    const loadInfo = (): void => {
      fetchSystemInfo().then(setSysInfo).catch(() => {});
    };
    loadInfo();
    const infoTimer = setInterval(loadInfo, 10000);
    return () => { clearInterval(timer); clearInterval(infoTimer); };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [canAdmin]);

  useEffect(() => {
    if (tab === 'versions' && canEngineer) loadVersions();
    if (tab === 'users' && canAdmin) refreshUsersAndSessions();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tab, canEngineer, canAdmin]);

  // 审计日志（admin）：进入审计 TAB 才加载并 15s 轮询
  useEffect(() => {
    if (!canAdmin || tab !== 'audit') return;
    const load = (): void => {
      void fetchAudit().then(setAudit).catch(() => {});
    };
    load();
    const timer = setInterval(load, 15000);
    return () => clearInterval(timer);
  }, [canAdmin, tab]);

  // 带鉴权的文件下载（OpenAPI 文档 / 诊断包）
  const downloadFile = async (url: string, fallback: string): Promise<void> => {
    const res = await fetch(gatewayUrl(url), { headers: { Authorization: `Bearer ${localStorage.getItem('fb_token') ?? ''}` } });
    if (!res.ok) { toast(t('sys.info.downloadFail'), false); return; }
    const blob = await res.blob();
    const m = /filename="([^"]+)"/.exec(res.headers.get('content-disposition') ?? '');
    const a = document.createElement('a');
    a.href = URL.createObjectURL(blob);
    a.download = m?.[1] ?? fallback;
    a.click();
    URL.revokeObjectURL(a.href);
  };

  const runFactoryReset = async (): Promise<void> => {
    setResetBusy(true);
    try {
      const res = await factoryReset(resetPurge);
      if (!res.ok) {
        const err = ((await res.json().catch(() => ({}))) as { error?: string }).error;
        toast(err ?? t('sys.info.resetFail'), false);
        return;
      }
      const body = (await res.json().catch(() => ({}))) as { storagePurged?: boolean; storagePurgeError?: string };
      if (resetPurge && body.storagePurged) toast(t('sys.info.resetDonePurge'));
      else if (resetPurge && !body.storagePurged) toast(`${t('sys.info.resetDone')} (${t('sys.info.purgeFail')}: ${body.storagePurgeError ?? '?'})`, false);
      else toast(t('sys.info.resetDone'));
      setResetConfirm('');
      setResetPurge(false);
      reloadNorthboundForm();
      fetchSystemInfo().then(setSysInfo).catch(() => {});
    } finally {
      setResetBusy(false);
    }
  };

  const restoreInputRef = useRef<HTMLInputElement>(null);

  const doRestoreBackup = async (file: File): Promise<void> => {
    try {
      const bundle = JSON.parse(await file.text()) as { format?: string; config?: unknown };
      if (bundle.format !== 'factorybridge-config@1') { toast(t('sys.info.restoreBadFormat'), false); return; }
      const r = await restoreConfigBackup(bundle);
      const missing = r.secretsMissing ?? [];
      if (missing.length > 0) {
        const list = missing.slice(0, 8).join(', ') + (missing.length > 8 ? ' …' : '');
        toast(t('sys.info.restoreSecretsMissing', { n: r.counts?.channels ?? 0, m: missing.length, list }), false);
      } else {
        toast(t('sys.info.restoreDone', { n: r.counts?.channels ?? 0 }));
      }
      reloadNorthboundForm();
      fetchSystemInfo().then(setSysInfo).catch(() => {});
      refreshUsersAndSessions();
    } catch (e) {
      toast(`${t('sys.info.restoreFail')}: ${e instanceof Error ? e.message : String(e)}`, false);
    }
  };

  const doRollbackVersion = async (v: ConfigVersion): Promise<void> => {
    if (!canAdmin) return;
    const ok = await confirmDialog({
      title: `确认回滚到配置版本 v${v.version}？`,
      message: `保存时间：${new Date(v.savedAt).toLocaleString()}（操作者：${v.actor || 'system'}）\n回滚会生成一个新的历史版本并立即热重载采集通道、告警与北向配置。`,
      confirmText: '确认回滚',
      danger: true,
    });
    if (!ok) return;
    setRollbackBusy(v.version);
    try {
      const res = await rollbackConfigVersion(v.version);
      toast(`已回滚至版本 v${v.version}（通道 ${res.counts?.channels ?? 0} 个，位号 ${res.counts?.tags ?? 0} 个）`);
      reloadNorthboundForm();
      fetchSystemInfo().then(setSysInfo).catch(() => {});
      loadVersions();
    } catch (e) {
      toast(e instanceof Error ? e.message : '配置回滚失败', false);
    } finally {
      setRollbackBusy(null);
    }
  };

  const saveNorthboundCfg = async (): Promise<void> => {
    if (!northbound || !canEngineer) return;
    const ms = Number(flushMsText);
    if (!Number.isFinite(ms) || ms < 100) {
      toast('批量刷新周期须为 ≥ 100ms 的有效数字', false);
      return;
    }
    setNbBusy(true);
    try {
      const d = await saveNorthbound({ ...northbound, dataFlushMs: Math.round(ms) });
      setNorthbound(d.config);
      setFlushMsText(String(d.config.dataFlushMs ?? 1000));
      setNbStatus(d.status);
      toast(t('sys.nb.saved'));
    } catch (e) {
      toast(e instanceof Error ? e.message : String(e), false);
    } finally {
      setNbBusy(false);
    }
  };

  // ===== 用户与会话管理（admin）=====
  const refreshUsers = (): void => { refreshUsersAndSessions(); };
  const apiError = async (res: Response): Promise<string> => {
    return ((await res.json().catch(() => ({}))) as { error?: string }).error ?? t('sys.users.failed');
  };
  const changeUserRole = async (u: ManagedUser, role: ConsoleUser['role']): Promise<void> => {
    const res = await updateUser(u.id, { role });
    if (!res.ok) { toast(await apiError(res), false); refreshUsers(); return; }
    toast(t('sys.users.saved'));
    refreshUsers();
  };
  const toggleUserDisabled = async (u: ManagedUser): Promise<void> => {
    const nextDisabled = !u.disabled;
    const res = await updateUser(u.id, { disabled: nextDisabled });
    if (!res.ok) { toast(await apiError(res), false); refreshUsers(); return; }
    toast(nextDisabled ? `已禁用账号 ${u.username}` : `已启用账号 ${u.username}`);
    refreshUsers();
  };
  const doUnlockUser = async (u: ManagedUser): Promise<void> => {
    const res = await unlockUser(u.id);
    if (!res.ok) { toast(await apiError(res), false); return; }
    toast(`已解锁账号 ${u.username}`);
    refreshUsers();
  };
  const doRevokeSession = async (s: ActiveSession): Promise<void> => {
    const ok = await confirmDialog({
      title: `确认强制下线会话 ${s.username} (${s.clientIp || 'local'})？`,
      danger: true,
      confirmText: '踢出下线',
    });
    if (!ok) return;
    try {
      await revokeSession(s.id);
      toast(`已踢出 ${s.username} 的在线会话`);
      refreshUsersAndSessions();
    } catch (e) {
      toast(e instanceof Error ? e.message : String(e), false);
    }
  };
  const applyReset = async (u: ManagedUser): Promise<void> => {
    const res = await updateUser(u.id, { password: resetPw });
    if (!res.ok) { toast(await apiError(res), false); return; }
    toast(t('sys.users.resetDone', { name: u.username }));
    setResetTarget(null);
    setResetPw('');
    refreshUsers();
  };
  const removeUser = async (u: ManagedUser): Promise<void> => {
    const res = await deleteUser(u.id);
    if (!res.ok) { toast(await apiError(res), false); return; }
    toast(t('sys.users.deleted', { name: u.username }));
    refreshUsers();
  };
  const addUser = async (): Promise<void> => {
    setUserBusy(true);
    try {
      await createUser(newUser.username, newUser.password, newUser.role);
      toast(t('sys.users.addDone', { name: newUser.username }));
      setNewUser({ username: '', password: '', role: 'operator' });
      refreshUsers();
    } catch (err) {
      toast(err instanceof Error ? err.message : t('sys.users.failed'), false);
    } finally {
      setUserBusy(false);
    }
  };

  // ===== 审计日志展示辅助 =====
  const auditFiltered = audit.filter((e) => {
    const f = auditFilter.trim().toLowerCase();
    if (!f) return true;
    return `${e.user} ${e.action} ${e.detail}`.toLowerCase().includes(f);
  });
  const actionChipCls = (a: string): string => {
    if (a.startsWith('tag.write') || a.startsWith('alarm.')) {
      return 'bg-amber-50 text-amber-700 border-amber-200';
    }
    if (a.startsWith('login') || a.startsWith('logout')) {
      return 'bg-slate-100 text-slate-500 border-slate-200';
    }
    return 'bg-indigo-50 text-indigo-700 border-indigo-200';
  };

  const fmtUptime = (sec: number): string => {
    if (sec < 60) return t('sys.info.uptimeSec', { s: sec });
    if (sec < 3600) return t('sys.info.uptimeMin', { m: Math.floor(sec / 60), s: sec % 60 });
    return t('sys.info.uptimeHour', { h: Math.floor(sec / 3600), m: Math.floor((sec % 3600) / 60) });
  };

  const storageOk = sysInfo?.storage.state === 'online';

  return (
    <div className="space-y-6 pb-12">
      <div className="flex justify-between items-center">
        <div>
          <h2 className="text-lg font-bold text-slate-800">{t('sys.title')}</h2>
          <p className="text-sm text-slate-500 mt-1">{t('sys.subtitle')}</p>
        </div>
      </div>

      {/* TAB：系统配置 / 配置版本(engineer+) / 用户与会话(admin) / 审计日志(admin) */}
      <div className="flex gap-1 border-b border-slate-200">
        <button
          onClick={() => setTab('config')}
          className={`px-4 py-2 text-sm font-bold border-b-2 -mb-px transition-colors ${
            tab === 'config' ? 'border-indigo-600 text-indigo-600' : 'border-transparent text-slate-400 hover:text-slate-600'
          }`}
        >
          {t('sys.title')}
        </button>
        <button
          data-testid="sys-tab-mcp"
          onClick={() => setTab('mcp')}
          className={`px-4 py-2 text-sm font-bold border-b-2 -mb-px transition-colors ${
            tab === 'mcp' ? 'border-indigo-600 text-indigo-600' : 'border-transparent text-slate-400 hover:text-slate-600'
          }`}
        >
          {t('sys.mcp.tab')}
        </button>
        {canEngineer && (
          <button
            onClick={() => setTab('versions')}
            className={`px-4 py-2 text-sm font-bold border-b-2 -mb-px transition-colors ${
              tab === 'versions' ? 'border-indigo-600 text-indigo-600' : 'border-transparent text-slate-400 hover:text-slate-600'
            }`}
          >
            {t('sys.tab.versions')}
          </button>
        )}
        {canAdmin && (
          <button
            onClick={() => setTab('users')}
            className={`px-4 py-2 text-sm font-bold border-b-2 -mb-px transition-colors ${
              tab === 'users' ? 'border-indigo-600 text-indigo-600' : 'border-transparent text-slate-400 hover:text-slate-600'
            }`}
          >
            {t('sys.users.title')}
          </button>
        )}
        {canAdmin && (
          <button
            onClick={() => setTab('audit')}
            className={`px-4 py-2 text-sm font-bold border-b-2 -mb-px transition-colors ${
              tab === 'audit' ? 'border-indigo-600 text-indigo-600' : 'border-transparent text-slate-400 hover:text-slate-600'
            }`}
          >
            {t('sys.audit.title')}
          </button>
        )}
      </div>

      {tab === 'mcp' && <McpSettingsSection />}

      {tab === 'config' && (
      <div className="grid grid-cols-1 xl:grid-cols-2 gap-6">
        {/* Left Column */}
        <div className="space-y-6">

          {/* WebAPI 服务状态（真实：监听端口/端点清单/OpenAPI 下载） */}
          <div className="bg-white rounded-xl border border-slate-200 shadow-sm overflow-hidden">
            <div className="px-6 py-4 border-b border-slate-100 flex items-center justify-between bg-slate-50">
              <div className="flex items-center gap-3">
                <div className="p-2 bg-blue-100 text-blue-600 rounded-lg"><Globe className="w-5 h-5" /></div>
                <h3 className="font-bold text-slate-800">{t('sys.api.title')}</h3>
              </div>
              <span className="flex items-center gap-1.5 text-xs font-medium text-emerald-600 bg-emerald-50 px-2 py-1 rounded-full border border-emerald-200">
                <span className="w-1.5 h-1.5 rounded-full bg-emerald-500 animate-pulse" />
                {t('sys.api.running')}
              </span>
            </div>
            <div className="p-6 space-y-4">
              <div className="text-xs text-slate-500">{t('sys.api.desc')}</div>
              <div className="grid grid-cols-2 gap-3 text-sm">
                <div className="px-3 py-2 bg-slate-50 border border-slate-200 rounded-md">
                  <div className="text-[10px] font-bold text-slate-400 uppercase tracking-wider">{t('sys.api.realPort')}</div>
                  <div className="font-mono font-semibold text-slate-800">
                    {sysInfo?.port ? `:${sysInfo.port}` : location.port ? `:${location.port}` : '—'}
                  </div>
                </div>
                <div className="px-3 py-2 bg-slate-50 border border-slate-200 rounded-md">
                  <div className="text-[10px] font-bold text-slate-400 uppercase tracking-wider">{t('sys.api.authMode')}</div>
                  <div className="font-mono font-semibold text-slate-800">Bearer JWT</div>
                </div>
              </div>
              <div>
                <div className="text-[10px] font-bold text-slate-400 uppercase tracking-wider mb-1.5">{t('sys.api.endpoints')}</div>
                <div className="px-3 py-2 bg-slate-900 rounded-md text-[11px] font-mono text-slate-300 space-y-0.5">
                  <div>GET&nbsp;&nbsp;/api/tags/live</div>
                  <div>GET&nbsp;&nbsp;/api/history</div>
                  <div>POST&nbsp;/api/tags/{'{id}'}/write</div>
                  <div>WS&nbsp;&nbsp;&nbsp;/ws</div>
                </div>
              </div>
              <div className="flex justify-end pt-1">
                <button
                  onClick={() => void downloadFile('/api/system/openapi.json', 'openapi.json')}
                  className="flex items-center px-3.5 py-1.5 text-xs font-bold text-slate-600 bg-white border border-slate-300 rounded-md hover:bg-slate-50"
                >
                  <Download className="w-3.5 h-3.5 mr-1.5" /> {t('sys.api.openapi')}
                </button>
              </div>
            </div>
          </div>

          {/* 北向 MQTT/Sparkplug B（决策 D7，真实受控表单） */}
          <div className="bg-white rounded-xl border border-slate-200 shadow-sm overflow-hidden h-fit">
            <div className="px-6 py-4 border-b border-slate-100 bg-slate-50 flex items-center justify-between">
              <div className="flex items-center gap-3">
                <div className="p-2 bg-teal-100 text-teal-600 rounded-lg"><Wifi className="w-5 h-5" /></div>
                <div>
                  <h3 className="font-bold text-slate-800">{t('sys.nb.title')}</h3>
                  <p className="text-[11px] text-slate-400">
                    {t('sys.nb.publishLine')}
                    {nbStatus && t('sys.nb.queueStatus', { queued: nbStatus.queued, published: nbStatus.published })}
                  </p>
                </div>
              </div>
              <button
                disabled={!canEngineer}
                title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
                onClick={() => setNorthbound((n) => (n ? { ...n, enabled: !n.enabled } : n))}
                className={`px-2.5 py-1 rounded-md text-xs font-bold border whitespace-nowrap shrink-0 disabled:opacity-40 disabled:cursor-not-allowed ${
                  northbound?.enabled ? 'bg-emerald-50 text-emerald-700 border-emerald-300' : 'bg-slate-100 text-slate-500 border-slate-200'
                }`}
              >
                {northbound?.enabled ? t('sys.nb.enabled') : t('sys.nb.disabled')}
              </button>
            </div>
            {northbound && (
              <div className="p-6 space-y-4">
                <div className="grid grid-cols-2 gap-4">
                  <div className="col-span-2">
                    <label className="block text-xs font-semibold text-slate-600 mb-1.5">{t('sys.nb.brokerUrl')}</label>
                    <input
                      value={northbound.url}
                      onChange={(e) => setNorthbound({ ...northbound, url: e.target.value })}
                      placeholder="mqtt://broker.local:1883"
                      className="w-full px-3 py-2 border border-slate-300 rounded-md text-sm font-mono focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
                    />
                  </div>
                  <div>
                    <label className="block text-xs font-semibold text-slate-600 mb-1.5">{t('sys.nb.groupId')}</label>
                    <input
                      value={northbound.groupId}
                      onChange={(e) => setNorthbound({ ...northbound, groupId: e.target.value })}
                      className="w-full px-3 py-2 border border-slate-300 rounded-md text-sm font-mono"
                    />
                  </div>
                  <div>
                    <label className="block text-xs font-semibold text-slate-600 mb-1.5">{t('sys.nb.edgeNodeId')}</label>
                    <input
                      value={northbound.edgeNodeId}
                      onChange={(e) => setNorthbound({ ...northbound, edgeNodeId: e.target.value })}
                      className="w-full px-3 py-2 border border-slate-300 rounded-md text-sm font-mono"
                    />
                  </div>
                  <div>
                    <label className="block text-xs font-semibold text-slate-600 mb-1.5">{t('sys.nb.username')}</label>
                    <input
                      value={northbound.username ?? ''}
                      onChange={(e) => setNorthbound({ ...northbound, username: e.target.value })}
                      className="w-full px-3 py-2 border border-slate-300 rounded-md text-sm font-mono"
                    />
                  </div>
                  <div>
                    <label className="block text-xs font-semibold text-slate-600 mb-1.5">{t('sys.nb.password')}</label>
                    <input
                      type="password"
                      value={northbound.password ?? ''}
                      placeholder={northbound.passwordSet ? t('sys.nb.passwordSet') : ''}
                      onChange={(e) => setNorthbound({ ...northbound, password: e.target.value })}
                      className="w-full px-3 py-2 border border-slate-300 rounded-md text-sm font-mono"
                    />
                  </div>
                  <div className="col-span-2">
                    <label className="block text-xs font-semibold text-slate-600 mb-1.5">{t('sys.nb.flushMs')}</label>
                    <input
                      type="text"
                      inputMode="numeric"
                      disabled={!canEngineer}
                      value={flushMsText}
                      onChange={(e) => setFlushMsText(e.target.value)}
                      className="w-full px-3 py-2 border border-slate-300 rounded-md text-sm font-mono disabled:bg-slate-50"
                    />
                  </div>
                  <details className="col-span-2 rounded-lg border border-slate-200 dark:border-slate-700 bg-slate-50 dark:bg-slate-800/60 px-3.5 py-2.5">
                    <summary className="text-xs font-bold text-slate-700 dark:text-slate-200 cursor-pointer select-none">
                      {t('sys.nb.tlsTitle')}
                      {(northbound.caCert || northbound.clientCert || northbound.clientKeySet) ? ' · Configured' : ''}
                    </summary>
                    <div className="mt-3 space-y-3">
                      <div>
                        <label className="block text-[11px] font-semibold text-slate-600 dark:text-slate-300 mb-1">{t('sys.nb.caCert')}</label>
                        <textarea
                          rows={2}
                          disabled={!canEngineer}
                          value={northbound.caCert ?? ''}
                          onChange={(e) => setNorthbound({ ...northbound, caCert: e.target.value })}
                          placeholder="-----BEGIN CERTIFICATE----- or /etc/certs/ca.crt"
                          className="w-full px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 text-slate-800 dark:text-slate-100 rounded-md text-xs font-mono"
                        />
                      </div>
                      <div className="grid grid-cols-1 md:grid-cols-2 gap-3">
                        <div>
                          <label className="block text-[11px] font-semibold text-slate-600 dark:text-slate-300 mb-1">{t('sys.nb.clientCert')}</label>
                          <textarea
                            rows={2}
                            disabled={!canEngineer}
                            value={northbound.clientCert ?? ''}
                            onChange={(e) => setNorthbound({ ...northbound, clientCert: e.target.value })}
                            placeholder="-----BEGIN CERTIFICATE----- or path"
                            className="w-full px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 text-slate-800 dark:text-slate-100 rounded-md text-xs font-mono"
                          />
                        </div>
                        <div>
                          <label className="block text-[11px] font-semibold text-slate-600 dark:text-slate-300 mb-1">{t('sys.nb.clientKey')}</label>
                          <textarea
                            rows={2}
                            disabled={!canEngineer}
                            value={northbound.clientKey ?? ''}
                            onChange={(e) => setNorthbound({ ...northbound, clientKey: e.target.value })}
                            placeholder={northbound.clientKeySet ? t('sys.nb.clientKeySet') : '-----BEGIN PRIVATE KEY----- or path'}
                            className="w-full px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-950 text-slate-800 dark:text-slate-100 rounded-md text-xs font-mono"
                          />
                        </div>
                      </div>
                      <label className="inline-flex items-center gap-2 text-xs text-slate-600 dark:text-slate-300 cursor-pointer">
                        <input
                          type="checkbox"
                          disabled={!canEngineer}
                          checked={Boolean(northbound.insecureSkipVerify)}
                          onChange={(e) => setNorthbound({ ...northbound, insecureSkipVerify: e.target.checked })}
                          className="rounded border-slate-300 dark:border-slate-600 text-indigo-600"
                        />
                        {t('sys.nb.insecureSkipVerify')}
                      </label>
                    </div>
                  </details>
                </div>
                <div className="flex items-center justify-between pt-1">
                  <span className="text-[11px] text-slate-400 font-mono">
                    {nbStatus?.connected
                      ? t('sys.nb.connected')
                      : nbStatus?.lastError
                        ? t('sys.nb.error', { error: nbStatus.lastError })
                        : t('sys.nb.disconnected')}
                    {nbStatus?.lastPublishAt ? ` · ${t('sys.nb.lastPublish')} ${new Date(nbStatus.lastPublishAt).toLocaleTimeString()}` : ''}
                  </span>
                  <div className="flex items-center gap-2">
                    <button
                      disabled={!canEngineer}
                      title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
                      onClick={() => void rebirthNorthbound().then(() => toast(t('sys.nb.rebirthToast'))).catch((e) => toast(e instanceof Error ? e.message : String(e), false))}
                      className="px-3 py-1.5 text-xs font-bold text-slate-600 bg-white border border-slate-300 rounded-md hover:bg-slate-50 disabled:opacity-40 disabled:cursor-not-allowed"
                    >
                      REBIRTH
                    </button>
                    <button
                      onClick={() => void saveNorthboundCfg()}
                      disabled={nbBusy || !canEngineer}
                      title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
                      className="flex items-center px-3.5 py-1.5 bg-indigo-600 text-white text-xs font-bold rounded-md hover:bg-indigo-700 disabled:opacity-40 disabled:cursor-not-allowed"
                    >
                      {nbBusy ? <Loader2 className="w-3.5 h-3.5 mr-1.5 animate-spin" /> : <Save className="w-3.5 h-3.5 mr-1.5" />} {t('sys.nb.saveApply')}
                    </button>
                  </div>
                </div>
              </div>
            )}
          </div>
        </div>

        {/* Right Column */}
        <div className="space-y-6">
          {/* 时序数据库摘要卡：完整连接/多库路由/Outbox/留存管理已独立为左侧「数据库」菜单 */}
          <div className="bg-white rounded-xl border border-slate-200 shadow-sm overflow-hidden h-fit">
            <div className="px-6 py-4 border-b border-slate-100 flex items-center justify-between bg-slate-50">
              <div className="flex items-center gap-3">
                <div className="p-2 bg-emerald-100 text-emerald-600 rounded-lg"><Database className="w-5 h-5" /></div>
                <div>
                  <h3 className="font-bold text-slate-800">{t('sys.db.title')}</h3>
                  <p className="text-[11px] text-slate-500">
                    {t('sys.db.sinksSummary', {
                      online: sysInfo?.storage.sinksOnline ?? (storageOk ? 1 : 0),
                      total: sysInfo?.storage.sinksTotal ?? 1,
                      queued: sysInfo?.storage.queued ?? 0,
                    })}
                  </p>
                </div>
              </div>
              <div className={`flex items-center gap-1.5 text-xs font-medium px-2.5 py-1 rounded-full border ${
                (sysInfo?.storage.sinksOnline ?? 0) > 0 || storageOk
                  ? 'text-emerald-600 bg-emerald-50 border-emerald-200'
                  : 'text-rose-600 bg-rose-50 border-rose-200'
              }`}>
                {(sysInfo?.storage.sinksOnline ?? 0) > 0 || storageOk ? <CheckCircle2 className="w-3.5 h-3.5" /> : <XCircle className="w-3.5 h-3.5" />}
                {(sysInfo?.storage.sinksOnline ?? 0) > 0 || storageOk ? t('sys.db.connected') : t('sys.db.disconnected')}
              </div>
            </div>

            <div className="p-5 flex flex-wrap items-center justify-between gap-4">
              <div className="flex items-center gap-5 text-xs">
                <div>
                  <div className="text-[10px] font-bold text-slate-400 uppercase">{t('sys.db.written')}</div>
                  <div className="font-mono font-bold text-emerald-700 text-sm mt-0.5">{(sysInfo?.storage.written ?? 0).toLocaleString()}</div>
                </div>
                <div>
                  <div className="text-[10px] font-bold text-slate-400 uppercase">{t('sys.db.queued')}</div>
                  <div className="font-mono font-bold text-slate-700 text-sm mt-0.5">{(sysInfo?.storage.queued ?? 0).toLocaleString()}</div>
                </div>
                <div>
                  <div className="text-[10px] font-bold text-slate-400 uppercase">{t('sys.db.dropped')}</div>
                  <div className={`font-mono font-bold text-sm mt-0.5 ${(sysInfo?.storage.dropped ?? 0) > 0 ? 'text-rose-700' : 'text-slate-700'}`}>
                    {(sysInfo?.storage.dropped ?? 0).toLocaleString()}
                  </div>
                </div>
              </div>
              <button
                type="button"
                onClick={() => onNavigate?.('databases')}
                className="inline-flex items-center gap-1.5 px-4 py-2 text-xs font-bold rounded-md bg-indigo-600 text-white hover:bg-indigo-700 transition-colors shadow-sm"
              >
                {t('sys.db.manageBtn')}
                <ArrowRight className="w-3.5 h-3.5" />
              </button>
            </div>
          </div>

          {/* 网关基础信息（FR-M9-07）：运行状态 / 诊断导出 / 恢复出厂 */}
          <div className="bg-white rounded-xl border border-slate-200 shadow-sm overflow-hidden h-fit">
            <div className="px-6 py-4 border-b border-slate-100 flex items-center justify-between bg-slate-50">
              <div className="flex items-center gap-3">
                <div className="p-2 bg-slate-200 text-slate-600 rounded-lg"><Cpu className="w-5 h-5" /></div>
                <div>
                  <h3 className="font-bold text-slate-800">{t('sys.info.title')}</h3>
                  <p className="text-[11px] text-slate-400">{t('sys.info.desc')}</p>
                </div>
              </div>
            </div>
            <div className="p-6 space-y-4">
              <div className="grid grid-cols-2 gap-3 text-sm">
                <div className="px-3 py-2 bg-slate-50 border border-slate-200 rounded-md">
                  <div className="text-[10px] font-bold text-slate-400 uppercase tracking-wider">{t('sys.info.version')}</div>
                  <div className="font-mono font-semibold text-slate-800">{sysInfo?.version ?? '—'}</div>
                </div>
                <div className="px-3 py-2 bg-slate-50 border border-slate-200 rounded-md">
                  <div className="text-[10px] font-bold text-slate-400 uppercase tracking-wider">{t('sys.info.uptime')}</div>
                  <div className="font-mono font-semibold text-slate-800">{sysInfo ? fmtUptime(sysInfo.uptimeSec) : '—'}</div>
                </div>
                <div className="px-3 py-2 bg-slate-50 border border-slate-200 rounded-md">
                  <div className="text-[10px] font-bold text-slate-400 uppercase tracking-wider">{t('sys.info.runtime')}</div>
                  <div className="font-mono font-semibold text-slate-800">
                    {sysInfo ? (sysInfo.goVersion || (sysInfo.node ? `Node ${sysInfo.node}` : '—')) : '—'}
                  </div>
                </div>
                <div className="px-3 py-2 bg-slate-50 border border-slate-200 rounded-md">
                  <div className="text-[10px] font-bold text-slate-400 uppercase tracking-wider">{t('sys.info.platform')}</div>
                  <div className="font-mono font-semibold text-slate-800">{sysInfo?.platform ?? '—'}</div>
                </div>
              </div>
              {sysInfo && (
                <div className="text-[11px] text-slate-400 font-mono">
                  {t('sys.info.counts', { ...sysInfo.counts })}
                </div>
              )}
              {me?.role === 'admin' && (
                <div className="flex items-center gap-2 pt-2 border-t border-slate-100">
                  <button
                    onClick={() => void downloadFile('/api/system/diag', 'factorybridge-diag.json')}
                    className="flex items-center px-3.5 py-1.5 text-xs font-bold text-slate-600 bg-white border border-slate-300 rounded-md hover:bg-slate-50"
                  >
                    <Download className="w-3.5 h-3.5 mr-1.5" /> {t('sys.info.diag')}
                  </button>
                </div>
              )}
              {/* 运维区（admin）：全量备份下载 / 恢复（B6，灾备；与恢复出厂对称） */}
              {me?.role === 'admin' && (
                <div className="pt-3 border-t border-slate-100">
                  <div className="text-xs font-bold text-slate-500 mb-2">{t('sys.info.ops')}</div>
                  <div className="flex flex-wrap items-center gap-2">
                    <button
                      onClick={() => { void downloadConfigBackup().then(() => toast(t('sys.info.backupDone'))).catch(() => toast(t('sys.info.backupFail'), false)); }}
                      className="flex items-center px-3.5 py-1.5 text-xs font-bold text-slate-700 bg-white border border-slate-300 rounded-md hover:bg-slate-50"
                    >
                      <Download className="w-3.5 h-3.5 mr-1.5" /> {t('sys.info.backup')}
                    </button>
                    <input
                      ref={restoreInputRef}
                      type="file"
                      accept=".json,application/json"
                      className="hidden"
                      onChange={(e) => {
                        const f = e.target.files?.[0];
                        if (f) void doRestoreBackup(f);
                        e.target.value = '';
                      }}
                    />
                    <button
                      onClick={() => restoreInputRef.current?.click()}
                      className="flex items-center px-3.5 py-1.5 text-xs font-bold text-slate-700 bg-white border border-slate-300 rounded-md hover:bg-slate-50"
                    >
                      <Upload className="w-3.5 h-3.5 mr-1.5" /> {t('sys.info.restore')}
                    </button>
                    <span className="text-[11px] text-slate-400">{t('sys.info.opsHint')}</span>
                  </div>
                </div>
              )}
              {/* 危险区：恢复出厂（admin） */}
              {me?.role === 'admin' && (
                <div className="pt-3 border-t border-rose-100">
                  <div className="text-xs font-bold text-rose-600 mb-2">{t('sys.info.danger')}</div>
                  {resetConfirm === '' ? (
                    <button
                      onClick={() => setResetConfirm('pending')}
                      className="flex items-center px-3.5 py-1.5 text-xs font-bold text-rose-600 bg-white border border-rose-300 rounded-md hover:bg-rose-50"
                    >
                      <RotateCcw className="w-3.5 h-3.5 mr-1.5" /> {t('sys.info.reset')}
                    </button>
                  ) : (
                    <div className="flex flex-wrap items-center gap-2">
                      <input
                        value={resetConfirm === 'pending' ? '' : resetConfirm}
                        onChange={(e) => setResetConfirm(e.target.value)}
                        placeholder={t('sys.info.resetPlaceholder')}
                        className="w-36 px-3 py-1.5 border border-rose-300 rounded-md text-xs font-mono focus:outline-none focus:ring-2 focus:ring-rose-500/20"
                      />
                      <button
                        onClick={() => void runFactoryReset()}
                        disabled={resetConfirm !== 'RESET' || resetBusy}
                        className="px-3 py-1.5 text-xs font-bold text-white bg-rose-600 rounded-md hover:bg-rose-700 disabled:opacity-50"
                      >
                        {resetBusy ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : t('sys.info.confirmReset')}
                      </button>
                      <button
                        onClick={() => setResetConfirm('')}
                        className="px-3 py-1.5 text-xs font-bold text-slate-600 bg-white border border-slate-300 rounded-md hover:bg-slate-50"
                      >
                        {t('sys.users.cancel')}
                      </button>
                      <label className="flex items-center gap-1.5 w-full text-[11px] text-slate-600 cursor-pointer select-none">
                        <input type="checkbox" checked={resetPurge} onChange={(e) => setResetPurge(e.target.checked)} className="accent-rose-600" />
                        {t('sys.info.purgeStorage')}
                      </label>
                      <span className="w-full text-[11px] text-rose-500">{t('sys.info.resetWarn')}</span>
                    </div>
                  )}
                </div>
              )}
            </div>
          </div>
        </div>
      </div>
      )}

      {/* 配置版本历史与回滚（engineer 可查，admin 可回滚） */}
      {tab === 'versions' && canEngineer && (
        <div className="bg-white rounded-xl border border-slate-200 shadow-sm overflow-hidden">
          <div className="px-6 py-4 border-b border-slate-100 bg-slate-50 flex items-center justify-between">
            <div className="flex items-center gap-3">
              <div className="p-2 bg-indigo-100 text-indigo-600 rounded-lg"><History className="w-5 h-5" /></div>
              <div>
                <h3 className="font-bold text-slate-800">{t('sys.versions.title')}</h3>
                <p className="text-[11px] text-slate-400">{t('sys.versions.desc')}</p>
              </div>
            </div>
            <button
              onClick={loadVersions}
              disabled={versionsLoading}
              className="flex items-center px-2.5 py-1.5 text-xs font-bold text-slate-600 bg-white border border-slate-300 rounded-md hover:bg-slate-50"
            >
              <RefreshCw className={`w-3.5 h-3.5 mr-1 ${versionsLoading ? 'animate-spin' : ''}`} /> {t('sys.versions.refresh')}
            </button>
          </div>
          <div className="overflow-x-auto">
            <table className="w-full text-left text-xs">
              <thead>
                <tr className="bg-slate-50/70 text-slate-500 text-[10px] uppercase font-bold border-b border-slate-200">
                  <th className="px-6 py-2.5">{t('sys.versions.colVer')}</th>
                  <th className="px-6 py-2.5">{t('sys.versions.colSavedAt')}</th>
                  <th className="px-6 py-2.5">{t('sys.versions.colActor')}</th>
                  <th className="px-6 py-2.5">{t('sys.versions.colSha')}</th>
                  <th className="px-6 py-2.5 text-right">{t('sys.versions.colAction')}</th>
                </tr>
              </thead>
              <tbody className="divide-y divide-slate-100">
                {versions.map((v, idx) => (
                  <tr key={v.version} className="hover:bg-slate-50/80">
                    <td className="px-6 py-3 font-mono font-bold text-slate-800">
                      v{v.version}
                      {idx === 0 && (
                        <span className="ml-2 px-1.5 py-0.5 rounded bg-emerald-50 text-emerald-700 border border-emerald-200 text-[10px]">{t('sys.versions.current')}</span>
                      )}
                    </td>
                    <td className="px-6 py-3 font-mono text-slate-500">{new Date(v.savedAt).toLocaleString()}</td>
                    <td className="px-6 py-3 font-mono text-slate-700">{v.actor || 'system'}</td>
                    <td className="px-6 py-3 font-mono text-slate-400" title={v.sha256}>{v.sha256.slice(0, 12)}</td>
                    <td className="px-6 py-3 text-right">
                      <button
                        disabled={idx === 0 || !canAdmin || rollbackBusy !== null}
                        title={!canAdmin ? ROLE_MIN_HINT.admin : idx === 0 ? t('sys.versions.alreadyCurrent') : t('sys.versions.rollbackBtn')}
                        onClick={() => void doRollbackVersion(v)}
                        className="inline-flex items-center gap-1 px-2.5 py-1 text-[11px] font-bold text-indigo-700 bg-indigo-50 border border-indigo-200 rounded-md hover:bg-indigo-100 disabled:opacity-40 disabled:cursor-not-allowed"
                      >
                        {rollbackBusy === v.version ? <Loader2 className="w-3 h-3 animate-spin" /> : <RotateCcw className="w-3 h-3" />}
                        {t('sys.versions.rollbackBtn')}
                      </button>
                    </td>
                  </tr>
                ))}
                {!versionsLoading && versions.length === 0 && (
                  <tr><td colSpan={5} className="px-6 py-8 text-center text-slate-400">{t('sys.versions.empty')}</td></tr>
                )}
              </tbody>
            </table>
          </div>
        </div>
      )}

      {/* 用户与在线会话管理（admin） */}
      {tab === 'users' && canAdmin && (
        <div className="space-y-6 max-w-4xl">
          <div className="bg-white rounded-xl border border-slate-200 shadow-sm overflow-hidden h-fit">
            <div className="px-6 py-4 border-b border-slate-100 flex items-center justify-between bg-slate-50">
              <div className="flex items-center gap-3">
                <div className="p-2 bg-indigo-100 text-indigo-600 rounded-lg"><Users className="w-5 h-5" /></div>
                <div>
                  <h3 className="font-bold text-slate-800">{t('sys.users.title')}</h3>
                  <p className="text-[11px] text-slate-400">{t('sys.users.desc')}</p>
                </div>
              </div>
            </div>
            <div className="p-6 space-y-2">
              {users.map((u) => (
                <div key={u.id} className="border border-slate-200 rounded-lg divide-y divide-slate-100">
                  <div className="flex items-center gap-2 px-3 py-2.5 flex-wrap">
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-2">
                        <span className={`text-sm font-bold truncate ${u.disabled ? 'text-slate-400 line-through' : 'text-slate-800'}`}>{u.username}</span>
                        {u.disabled && (
                          <span className="shrink-0 text-[10px] font-bold px-1.5 py-0.5 rounded bg-rose-50 text-rose-700 border border-rose-200">{t('sys.users.disabledBadge')}</span>
                        )}
                        {u.mustChangePassword && (
                          <span className="shrink-0 text-[10px] font-bold px-1.5 py-0.5 rounded bg-amber-50 text-amber-700 border border-amber-200">
                            {t('sys.users.mustBadge')}
                          </span>
                        )}
                      </div>
                      <div className="text-[11px] text-slate-400">
                        {t('sys.users.createdAt')}: {u.createdAt ? new Date(u.createdAt).toLocaleDateString() : '—'}
                      </div>
                    </div>
                    <select
                      value={u.role}
                      disabled={u.id === me.id}
                      onChange={(e) => void changeUserRole(u, e.target.value as ConsoleUser['role'])}
                      className="shrink-0 px-2 py-1.5 border border-slate-300 rounded-md text-xs font-semibold text-slate-700 focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500 disabled:bg-slate-50"
                    >
                      <option value="admin">{t('role.admin')}</option>
                      <option value="engineer">{t('role.engineer')}</option>
                      <option value="operator">{t('role.operator')}</option>
                      <option value="viewer">{t('role.viewer')}</option>
                    </select>
                    <button
                      onClick={() => void toggleUserDisabled(u)}
                      disabled={u.id === me.id}
                      title={u.id === me.id ? '不能禁用当前登录账号' : u.disabled ? '重新启用账号' : '禁用账号并踢下线'}
                      className={`shrink-0 flex items-center px-2.5 py-1.5 text-xs font-bold border rounded-md disabled:opacity-40 disabled:cursor-not-allowed ${
                        u.disabled ? 'text-emerald-700 bg-emerald-50 border-emerald-200 hover:bg-emerald-100' : 'text-amber-700 bg-white border-amber-200 hover:bg-amber-50'
                      }`}
                    >
                      <Ban className="w-3.5 h-3.5 mr-1" /> {u.disabled ? '启用' : '禁用'}
                    </button>
                    <button
                      onClick={() => void doUnlockUser(u)}
                      title="清除登录失败锁定计数"
                      className="shrink-0 flex items-center px-2.5 py-1.5 text-xs font-bold text-slate-600 bg-white border border-slate-300 rounded-md hover:bg-slate-50"
                    >
                      <Unlock className="w-3.5 h-3.5 mr-1" /> 解锁
                    </button>
                    <button
                      onClick={() => { setResetTarget(resetTarget === u.id ? null : u.id); setResetPw(''); }}
                      className="shrink-0 flex items-center px-2.5 py-1.5 text-xs font-bold text-slate-600 bg-white border border-slate-300 rounded-md hover:bg-slate-50"
                    >
                      <KeyRound className="w-3.5 h-3.5 mr-1" /> {t('sys.users.reset')}
                    </button>
                    <button
                      onClick={() => void removeUser(u)}
                      disabled={u.id === me.id}
                      title={u.id === me.id ? t('sys.users.cannotDeleteSelf') : undefined}
                      className="shrink-0 p-1.5 text-slate-400 border border-slate-200 rounded-md hover:text-rose-600 hover:border-rose-200 disabled:opacity-40 disabled:hover:text-slate-400 disabled:hover:border-slate-200"
                    >
                      <Trash2 className="w-3.5 h-3.5" />
                    </button>
                  </div>
                  {resetTarget === u.id && (
                    <div className="flex items-center gap-2 px-3 py-2.5 bg-slate-50">
                      <input
                        type="password"
                        value={resetPw}
                        onChange={(e) => setResetPw(e.target.value)}
                        placeholder={t('sys.users.newPassword')}
                        className="flex-1 min-w-0 px-3 py-1.5 border border-slate-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
                      />
                      <button
                        onClick={() => void applyReset(u)}
                        disabled={resetPw.length < 12}
                        className="shrink-0 px-3 py-1.5 bg-indigo-600 text-white text-xs font-bold rounded-md hover:bg-indigo-700 disabled:opacity-50"
                      >
                        {t('sys.users.apply')}
                      </button>
                      <button
                        onClick={() => setResetTarget(null)}
                        className="shrink-0 px-3 py-1.5 text-xs font-bold text-slate-600 bg-white border border-slate-300 rounded-md hover:bg-slate-50"
                      >
                        {t('sys.users.cancel')}
                      </button>
                    </div>
                  )}
                </div>
              ))}

              {/* 新建用户 */}
              <div className="border-t border-slate-100 pt-4 mt-3">
                <h4 className="text-xs font-bold text-slate-400 uppercase tracking-wider mb-3">{t('sys.users.add')}</h4>
                <div className="grid grid-cols-1 md:grid-cols-2 gap-2">
                  <input
                    value={newUser.username}
                    onChange={(e) => setNewUser({ ...newUser, username: e.target.value })}
                    placeholder={t('sys.users.username')}
                    className="px-3 py-2 border border-slate-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
                  />
                  <input
                    type="password"
                    value={newUser.password}
                    onChange={(e) => setNewUser({ ...newUser, password: e.target.value })}
                    placeholder={t('sys.users.initialPassword')}
                    className="px-3 py-2 border border-slate-300 rounded-md text-sm focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
                  />
                  <select
                    value={newUser.role}
                    onChange={(e) => setNewUser({ ...newUser, role: e.target.value as ConsoleUser['role'] })}
                    className="px-3 py-2 border border-slate-300 rounded-md text-sm text-slate-700 focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
                  >
                    <option value="admin">{t('role.admin')}</option>
                    <option value="engineer">{t('role.engineer')}</option>
                    <option value="operator">{t('role.operator')}</option>
                    <option value="viewer">{t('role.viewer')}</option>
                  </select>
                  <button
                    onClick={() => void addUser()}
                    disabled={!newUser.username || newUser.password.length < 12 || userBusy}
                    className="flex items-center justify-center px-3 py-2 bg-indigo-600 text-white text-sm font-bold rounded-md hover:bg-indigo-700 disabled:opacity-50"
                  >
                    {userBusy ? <Loader2 className="w-4 h-4 mr-1.5 animate-spin" /> : <Plus className="w-4 h-4 mr-1.5" />}
                    {t('sys.users.add')}
                  </button>
                </div>
              </div>
            </div>
          </div>

          {/* 活跃会话列表与踢出下线 */}
          <div className="bg-white rounded-xl border border-slate-200 shadow-sm overflow-hidden">
            <div className="px-6 py-4 border-b border-slate-100 flex items-center justify-between bg-slate-50">
              <div className="flex items-center gap-3">
                <div className="p-2 bg-emerald-100 text-emerald-600 rounded-lg"><ShieldCheck className="w-5 h-5" /></div>
                <div>
                  <h3 className="font-bold text-slate-800">在线会话管理 ({sessions.length})</h3>
                  <p className="text-[11px] text-slate-400">查看当前活跃登录会话并支持强制踢出下线</p>
                </div>
              </div>
              <button
                onClick={refreshUsersAndSessions}
                className="flex items-center px-2.5 py-1.5 text-xs font-bold text-slate-600 bg-white border border-slate-300 rounded-md hover:bg-slate-50"
              >
                <RefreshCw className="w-3.5 h-3.5 mr-1" /> 刷新
              </button>
            </div>
            <div className="divide-y divide-slate-100">
              {sessions.map((s) => (
                <div key={s.id} className="px-6 py-3 flex items-center gap-3 text-xs">
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-2">
                      <span className="font-bold text-slate-800">{s.username}</span>
                      <span className="font-mono text-slate-500">{s.clientIp || 'loopback'}</span>
                      {s.current && (
                        <span className="px-1.5 py-0.5 rounded bg-emerald-50 text-emerald-700 border border-emerald-200 text-[10px] font-bold">当前会话</span>
                      )}
                    </div>
                    <div className="text-[11px] text-slate-400 truncate mt-0.5">
                      最近活跃：{new Date(s.lastSeenAt).toLocaleString()} · {s.userAgent || 'API Client'}
                    </div>
                  </div>
                  <button
                    disabled={s.current}
                    title={s.current ? '请使用右上角退出当前会话' : '强制踢出该会话'}
                    onClick={() => void doRevokeSession(s)}
                    className="shrink-0 flex items-center gap-1 px-2.5 py-1 text-[11px] font-bold text-rose-600 bg-white border border-rose-200 rounded-md hover:bg-rose-50 disabled:opacity-40 disabled:cursor-not-allowed"
                  >
                    <LogOut className="w-3 h-3" /> 踢出
                  </button>
                </div>
              ))}
              {sessions.length === 0 && (
                <div className="px-6 py-6 text-center text-xs text-slate-400">暂无在线会话</div>
              )}
            </div>
          </div>
        </div>
      )}

      {/* 审计日志（FR-M10-03，admin）：配置变更/写操作/下发/登录全量留痕 */}
      {tab === 'audit' && canAdmin && (
        <div className="bg-white rounded-xl border border-slate-200 shadow-sm overflow-hidden">
          <div className="px-6 py-4 border-b border-slate-100 flex flex-wrap items-center gap-3 justify-between bg-slate-50">
            <div className="flex items-center gap-3">
              <div className="p-2 bg-slate-200 text-slate-600 rounded-lg"><ScrollText className="w-5 h-5" /></div>
              <div>
                <h3 className="font-bold text-slate-800">{t('sys.audit.title')}</h3>
                <p className="text-[11px] text-slate-400">{t('sys.audit.desc')}</p>
              </div>
            </div>
            <div className="flex items-center gap-2">
              <input
                value={auditFilter}
                onChange={(e) => setAuditFilter(e.target.value)}
                placeholder={t('sys.audit.filterPlaceholder')}
                className="w-56 px-3 py-1.5 border border-slate-300 rounded-md text-xs focus:outline-none focus:ring-2 focus:ring-indigo-500/20 focus:border-indigo-500"
              />
              <button
                onClick={() => void fetchAudit().then(setAudit).catch(() => {})}
                className="flex items-center px-2.5 py-1.5 text-xs font-bold text-slate-600 bg-white border border-slate-300 rounded-md hover:bg-slate-50"
              >
                <RefreshCw className="w-3.5 h-3.5 mr-1" /> {t('sys.audit.refresh')}
              </button>
            </div>
          </div>
          <div className="max-h-[420px] overflow-auto">
            {auditFiltered.length === 0 ? (
              <div className="px-6 py-8 text-center text-xs text-slate-400">{t('sys.audit.empty')}</div>
            ) : (
              <div className="divide-y divide-slate-100">
                {auditFiltered.map((e, i) => (
                  <div key={i} className="flex items-start gap-3 px-6 py-2 text-xs">
                    <span className="shrink-0 w-[152px] pt-0.5 font-mono text-slate-400">
                      {new Date(e.ts).toLocaleString()}
                    </span>
                    <span className="shrink-0 w-20 pt-0.5 font-bold text-slate-700 truncate" title={e.user}>
                      {e.user}
                    </span>
                    <span className={`shrink-0 px-1.5 py-0.5 rounded font-bold border ${actionChipCls(e.action)}`}>
                      {e.action}
                    </span>
                    <span className="flex-1 pt-0.5 text-slate-600 break-all" title={e.detail}>
                      {e.detail}
                    </span>
                  </div>
                ))}
              </div>
            )}
          </div>
        </div>
      )}

    </div>
  );
}
