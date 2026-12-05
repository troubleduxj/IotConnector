import React, { useEffect, useState } from 'react';
import {
  CheckCircle2, XCircle, Play, Save, Trash2, Loader2, Wrench, ShieldCheck, Info,
} from 'lucide-react';
import {
  updateDatabase, deleteDatabase, testDatabaseById, testDatabaseAdHoc, initDatabaseById,
  ApiError,
  type DatabaseDriverDescriptor, type DatabaseRoutingPolicy, type DatabaseSink, type DatabaseTestReport, type GatewayChannel,
} from '../../api';
import { Toggle } from '../../components/ui';
import { toast } from '../../components/Toast';
import { confirmDialog } from '../../components/confirm';
import { useI18n } from '../../i18n';
import { useAuth, ROLE_MIN_HINT } from '../../auth';

interface Props {
  sink: DatabaseSink;
  driver?: DatabaseDriverDescriptor;
  channels: GatewayChannel[];
  onSaved: (preferredId?: string) => Promise<void>;
  onDeleted: () => Promise<void>;
}

export default function SinkConnectionTab({ sink, driver, channels, onSaved, onDeleted }: Props): React.JSX.Element {
  const { t, lang } = useI18n();
  const { can } = useAuth();
  const canAdmin = can('admin');
  const canEngineer = can('engineer');
  const isBuiltin = sink.source === 'builtin';

  const [name, setName] = useState(sink.name);
  const [enabled, setEnabled] = useState(sink.enabled);
  const [maxQueue, setMaxQueue] = useState(String(sink.maxQueue || 100000));
  const [params, setParams] = useState<Record<string, unknown>>({ ...(sink.params ?? {}) });
  const [routing, setRouting] = useState<DatabaseRoutingPolicy>({
    mode: sink.routing.mode || 'all',
    channelIds: [...(sink.routing.channelIds ?? [])],
    writeAlarms: Boolean(sink.routing.writeAlarms),
    isPrimaryReader: Boolean(sink.routing.isPrimaryReader),
  });
  const [dirty, setDirty] = useState(false);

  const [saving, setSaving] = useState(false);
  const [testing, setTesting] = useState(false);
  const [initing, setIniting] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const [testReport, setTestReport] = useState<DatabaseTestReport | null>(null);

  // 仅在切换选中数据源时重置表单，后台 5s 状态轮询绝不覆盖未保存的编辑草稿
  useEffect(() => {
    setName(sink.name);
    setEnabled(sink.enabled);
    setMaxQueue(String(sink.maxQueue || 100000));
    setParams({ ...(sink.params ?? {}) });
    setRouting({
      mode: sink.routing.mode || 'all',
      channelIds: [...(sink.routing.channelIds ?? [])],
      writeAlarms: Boolean(sink.routing.writeAlarms),
      isPrimaryReader: Boolean(sink.routing.isPrimaryReader),
    });
    setDirty(false);
    setTestReport(null);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [sink.id]);

  const setParamValue = (key: string, val: unknown): void => {
    setParams((prev) => ({ ...prev, [key]: val }));
    setDirty(true);
  };

  const toggleChannel = (channelId: string): void => {
    setRouting((prev) => {
      const list = prev.channelIds ?? [];
      const next = list.includes(channelId) ? list.filter((c) => c !== channelId) : [...list, channelId];
      return { ...prev, channelIds: next };
    });
    setDirty(true);
  };

  const handleSave = async (): Promise<void> => {
    setSaving(true);
    try {
      const mq = Number(maxQueue);
      if (isBuiltin) {
        await updateDatabase(sink.id, {
          name: name.trim() || sink.name,
          routing: { ...routing },
        });
      } else {
        await updateDatabase(sink.id, {
          name: name.trim() || sink.name,
          enabled,
          maxQueue: Number.isFinite(mq) && mq >= 100 ? Math.round(mq) : 100000,
          params,
          routing,
        });
      }
      setDirty(false);
      toast(lang === 'zh' ? '数据源配置已保存并热生效' : 'Database configuration saved & hot-reloaded');
      await onSaved(sink.id);
    } catch (e) {
      toast(String((e as Error).message ?? e), false);
    } finally {
      setSaving(false);
    }
  };

  const handleTest = async (): Promise<void> => {
    setTesting(true);
    setTestReport(null);
    try {
      const res = dirty && !isBuiltin
        ? await testDatabaseAdHoc({ id: sink.id, name, driver: sink.driver, enabled, params, routing })
        : await testDatabaseById(sink.id);
      setTestReport(res.report);
      if (res.ok) {
        toast(lang === 'zh' ? `连通性测试通过（${res.report.latencyMs}ms）` : `Connection OK (${res.report.latencyMs}ms)`);
      } else {
        toast(res.report.error || (lang === 'zh' ? '连接测试未通过' : 'Connection test failed'), false);
      }
      await onSaved(sink.id);
    } catch (e) {
      toast(String((e as Error).message ?? e), false);
    } finally {
      setTesting(false);
    }
  };

  const handleInit = async (): Promise<void> => {
    setIniting(true);
    try {
      await initDatabaseById(sink.id);
      toast(lang === 'zh' ? '库表初始化完成（幂等操作）' : 'Database schema initialized');
      await onSaved(sink.id);
    } catch (e) {
      toast(String((e as Error).message ?? e), false);
    } finally {
      setIniting(false);
    }
  };

  const handleDelete = async (): Promise<void> => {
    const ok = await confirmDialog({
      title: lang === 'zh' ? `确认删除数据源 "${sink.name}"？` : `Delete data source "${sink.name}"?`,
      message: lang === 'zh'
        ? '删除后网关将停止向该时序库写入并释放连接，已落盘的历史数据不会被删除。'
        : 'The gateway will stop writing to this data source. Already-persisted remote data is not deleted.',
      danger: true,
    });
    if (!ok) return;
    setDeleting(true);
    try {
      await deleteDatabase(sink.id, { purgeOutbox: true });
      toast(lang === 'zh' ? '数据源已删除' : 'Data source deleted');
      await onDeleted();
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) {
        const forceOk = await confirmDialog({
          title: lang === 'zh' ? '存在存储规则引用，是否强制删除？' : 'Referenced by Storage Rules — force delete?',
          message: e.message,
          danger: true,
        });
        if (forceOk) {
          try {
            await deleteDatabase(sink.id, { force: true, purgeOutbox: true });
            toast(lang === 'zh' ? '数据源已强制删除并解绑存储规则' : 'Force deleted and detached rules');
            await onDeleted();
          } catch (e2) {
            toast(String((e2 as Error).message ?? e2), false);
          }
        }
      } else {
        toast(String((e as Error).message ?? e), false);
      }
    } finally {
      setDeleting(false);
    }
  };

  const fields = driver?.fields ?? [];

  return (
    <div className="space-y-6">
      {isBuiltin && (
        <div className="flex items-start gap-2.5 p-3.5 rounded-lg bg-slate-50 dark:bg-slate-800/70 border border-slate-200 dark:border-slate-700 text-xs text-slate-600 dark:text-slate-300">
          <Info className="w-4 h-4 text-indigo-500 shrink-0 mt-0.5" />
          <div>
            {lang === 'zh'
              ? '此数据源为网关内置 SQLite 历史库（gateway.db），开箱即用无需外部配置。可在此切换其是否为「历史查询」默认主库，并在「库表与留存」页查看本地表行数与磁盘占用。'
              : 'Built-in embedded SQLite historian (gateway.db). Ready out of the box; inspect table counts & disk size under Schema & Retention.'}
          </div>
        </div>
      )}

      {sink.source === 'env' && (
        <div className="flex items-start gap-2.5 p-3.5 rounded-lg bg-sky-50 dark:bg-sky-950/40 border border-sky-200 dark:border-sky-800 text-xs text-sky-800 dark:text-sky-200">
          <ShieldCheck className="w-4 h-4 text-sky-600 dark:text-sky-400 shrink-0 mt-0.5" />
          <div>
            {lang === 'zh'
              ? '当前配置由启动环境变量（TDENGINE_URL 等）自动引导。点击「保存并热生效」后，将无缝转为配置中心版本化托管（密码继续只写不读脱敏保存）。'
              : 'Bootstrapped from startup environment variables. Saving will transition it into versioned gateway configuration with write-only secret preservation.'}
          </div>
        </div>
      )}

      {/* 基本信息与开关 */}
      <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
        <div>
          <label className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">{t('db.field.name')}</label>
          <input
            value={name}
            disabled={!canAdmin}
            onChange={(e) => { setName(e.target.value); setDirty(true); }}
            className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 rounded-md text-sm bg-white dark:bg-slate-800 text-slate-900 dark:text-slate-100 disabled:opacity-60"
          />
        </div>
        {!isBuiltin && (
          <div className="flex items-end justify-between gap-4 pb-1">
            <div className="flex items-center gap-3">
              <Toggle
                checked={enabled}
                disabled={!canAdmin}
                onChange={(v) => { setEnabled(v); setDirty(true); }}
                label={t('db.field.enabled')}
                title={!canAdmin ? ROLE_MIN_HINT.admin : undefined}
              />
              <span className="text-sm font-medium text-slate-700 dark:text-slate-200">{t('db.field.enabled')}</span>
            </div>
            <div className="w-36">
              <label className="block text-[11px] font-semibold text-slate-500 dark:text-slate-400 mb-1">{t('db.field.maxQueue')}</label>
              <input
                type="number"
                min={100}
                max={2000000}
                disabled={!canAdmin}
                value={maxQueue}
                onChange={(e) => { setMaxQueue(e.target.value); setDirty(true); }}
                className="w-full px-2.5 py-1.5 border border-slate-300 dark:border-slate-700 rounded-md text-xs font-mono bg-white dark:bg-slate-800 text-slate-900 dark:text-slate-100 disabled:opacity-60"
              />
            </div>
          </div>
        )}
      </div>

      {/* 驱动专属动态连接表单 */}
      {!isBuiltin && fields.length > 0 && (
        <div className="pt-4 border-t border-slate-100 dark:border-slate-800">
          <h4 className="text-xs font-bold text-slate-500 dark:text-slate-400 uppercase tracking-wider mb-3">
            {driver?.displayName ?? sink.driver} {lang === 'zh' ? '连接参数' : 'Connection Parameters'}
          </h4>
          <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
            {fields.map((field) => {
              const isSecretSet = Boolean(field.secret && params[`${field.key}Set`]);
              const val = params[field.key] ?? '';
              return (
                <div key={field.key} className={field.type === 'url' ? 'md:col-span-2' : ''}>
                  <div className="flex items-center justify-between mb-1.5">
                    <label className="text-xs font-semibold text-slate-600 dark:text-slate-300">
                      {lang === 'zh' ? field.label : field.labelEn}
                      {field.required && <span className="text-rose-500 ml-0.5">*</span>}
                    </label>
                    {isSecretSet && (
                      <span className="text-[10px] font-medium px-1.5 py-0.5 rounded bg-emerald-50 dark:bg-emerald-950/60 text-emerald-700 dark:text-emerald-300 border border-emerald-200 dark:border-emerald-800">
                        {lang === 'zh' ? '已设置（留空保留）' : 'Saved (blank keeps)'}
                      </span>
                    )}
                  </div>
                  <input
                    type={field.type === 'password' ? 'password' : field.type === 'number' ? 'number' : 'text'}
                    disabled={!canAdmin}
                    value={String(val)}
                    placeholder={isSecretSet ? '••••••••' : field.placeholder}
                    onChange={(e) => setParamValue(field.key, field.type === 'number' ? Number(e.target.value) : e.target.value)}
                    className={`w-full px-3 py-2 border border-slate-300 dark:border-slate-700 rounded-md text-sm bg-white dark:bg-slate-800 text-slate-900 dark:text-slate-100 disabled:opacity-60 ${
                      field.type === 'url' || field.type === 'number' ? 'font-mono' : ''
                    }`}
                  />
                  {(field.helpText || field.helpTextEn) && (
                    <p className="text-[11px] text-slate-400 dark:text-slate-500 mt-1">
                      {lang === 'zh' ? field.helpText : (field.helpTextEn || field.helpText)}
                    </p>
                  )}
                </div>
              );
            })}
          </div>
        </div>
      )}

      {/* 写入路由与角色策略 */}
      <div className="pt-4 border-t border-slate-100 dark:border-slate-800 space-y-4">
        <h4 className="text-xs font-bold text-slate-500 dark:text-slate-400 uppercase tracking-wider">{t('db.routing.title')}</h4>

        {!isBuiltin && (
          <div>
            <label className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">{t('db.routing.mode')}</label>
            <select
              disabled={!canAdmin}
              value={routing.mode}
              onChange={(e) => {
                setRouting((prev) => ({ ...prev, mode: e.target.value as DatabaseRoutingPolicy['mode'] }));
                setDirty(true);
              }}
              className="w-full md:w-80 px-3 py-2 border border-slate-300 dark:border-slate-700 rounded-md text-sm bg-white dark:bg-slate-800 text-slate-900 dark:text-slate-100 disabled:opacity-60"
            >
              <option value="all">{t('db.routing.mode.all')}</option>
              <option value="channels">{t('db.routing.mode.channels')}</option>
              <option value="rules_only">{t('db.routing.mode.rules_only')}</option>
              <option value="disabled">{t('db.routing.mode.disabled')}</option>
            </select>
          </div>
        )}

        {!isBuiltin && routing.mode === 'channels' && (
          <div className="p-3.5 rounded-lg bg-slate-50 dark:bg-slate-800/50 border border-slate-200 dark:border-slate-700">
            <div className="text-xs font-semibold text-slate-600 dark:text-slate-300 mb-2">{t('db.routing.channelsLabel')}</div>
            {channels.length === 0 ? (
              <div className="text-xs text-slate-400">{t('db.routing.noChannels')}</div>
            ) : (
              <div className="grid grid-cols-1 sm:grid-cols-2 md:grid-cols-3 gap-2">
                {channels.map((ch) => {
                  const checked = (routing.channelIds ?? []).includes(ch.id);
                  return (
                    <label
                      key={ch.id}
                      className={`flex items-center gap-2 px-2.5 py-1.5 rounded-md border text-xs cursor-pointer transition-colors ${
                        checked
                          ? 'bg-indigo-50 dark:bg-indigo-950/50 border-indigo-300 dark:border-indigo-700 text-indigo-800 dark:text-indigo-200'
                          : 'bg-white dark:bg-slate-900 border-slate-200 dark:border-slate-700 text-slate-600 dark:text-slate-300'
                      }`}
                    >
                      <input
                        type="checkbox"
                        disabled={!canAdmin}
                        checked={checked}
                        onChange={() => toggleChannel(ch.id)}
                        className="rounded accent-indigo-600"
                      />
                      <span className="truncate font-medium">{ch.name}</span>
                    </label>
                  );
                })}
              </div>
            )}
          </div>
        )}

        <div className="flex flex-wrap items-center gap-6">
          {!isBuiltin && sink.status.capabilities.alarms && (
            <div className="flex items-center gap-2.5">
              <Toggle
                checked={routing.writeAlarms}
                disabled={!canAdmin}
                onChange={(v) => { setRouting((prev) => ({ ...prev, writeAlarms: v })); setDirty(true); }}
                label={t('db.routing.writeAlarms')}
              />
              <span className="text-sm text-slate-700 dark:text-slate-200">{t('db.routing.writeAlarms')}</span>
            </div>
          )}
          {sink.status.capabilities.read && (
            <div className="flex items-center gap-2.5">
              <Toggle
                checked={routing.isPrimaryReader}
                disabled={!canAdmin}
                onChange={(v) => { setRouting((prev) => ({ ...prev, isPrimaryReader: v })); setDirty(true); }}
                label={t('db.routing.primaryReader')}
              />
              <span className="text-sm text-slate-700 dark:text-slate-200">{t('db.routing.primaryReader')}</span>
            </div>
          )}
        </div>
      </div>

      {/* 三步连通性诊断结果卡片 */}
      {testReport && (
        <div
          className={`p-4 rounded-lg border text-xs space-y-2.5 ${
            testReport.ok
              ? 'bg-emerald-50/70 dark:bg-emerald-950/30 border-emerald-200 dark:border-emerald-800'
              : 'bg-rose-50/70 dark:bg-rose-950/30 border-rose-200 dark:border-rose-800'
          }`}
        >
          <div className="flex items-center justify-between font-semibold">
            <span className={`flex items-center gap-1.5 ${testReport.ok ? 'text-emerald-700 dark:text-emerald-300' : 'text-rose-700 dark:text-rose-300'}`}>
              {testReport.ok ? <CheckCircle2 className="w-4 h-4" /> : <XCircle className="w-4 h-4" />}
              {testReport.ok
                ? `${lang === 'zh' ? '连通性检查通过' : 'Connection Verified'}${testReport.version ? ` · ${testReport.version}` : ''}`
                : (testReport.error || (lang === 'zh' ? '连通性检查失败' : 'Connection Failed'))}
            </span>
            <span className="font-mono text-slate-500 dark:text-slate-400">RTT {testReport.latencyMs}ms</span>
          </div>
          {testReport.steps.length > 0 && (
            <div className="space-y-1.5 pt-1 border-t border-slate-200/60 dark:border-slate-700/60">
              {testReport.steps.map((step) => (
                <div key={step.name} className="flex items-center justify-between gap-2">
                  <div className="flex items-center gap-2 min-w-0">
                    {step.ok ? (
                      <CheckCircle2 className="w-3.5 h-3.5 text-emerald-600 dark:text-emerald-400 shrink-0" />
                    ) : (
                      <XCircle className="w-3.5 h-3.5 text-rose-600 dark:text-rose-400 shrink-0" />
                    )}
                    <span className="font-medium text-slate-700 dark:text-slate-200 shrink-0">{step.label}</span>
                    <span className="text-slate-500 dark:text-slate-400 truncate">{step.detail}</span>
                  </div>
                  <span className="font-mono text-[11px] text-slate-400 shrink-0">{step.latencyMs}ms</span>
                </div>
              ))}
            </div>
          )}
        </div>
      )}

      {/* 底部操作栏 */}
      <div className="flex flex-wrap items-center justify-between gap-3 pt-4 border-t border-slate-100 dark:border-slate-800">
        <div className="flex items-center gap-2">
          <button
            type="button"
            disabled={testing || !canEngineer}
            title={!canEngineer ? ROLE_MIN_HINT.engineer : undefined}
            onClick={() => void handleTest()}
            className="inline-flex items-center gap-1.5 px-3.5 py-2 text-xs font-semibold rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-700 dark:text-slate-200 hover:bg-slate-50 dark:hover:bg-slate-700 disabled:opacity-40 disabled:cursor-not-allowed"
          >
            {testing ? <Loader2 className="w-3.5 h-3.5 animate-spin text-emerald-600" /> : <Play className="w-3.5 h-3.5 text-emerald-600" />}
            {t('db.action.test')}
          </button>
          {!isBuiltin && (
            <button
              type="button"
              disabled={initing || !canAdmin}
              title={!canAdmin ? ROLE_MIN_HINT.admin : undefined}
              onClick={() => void handleInit()}
              className="inline-flex items-center gap-1.5 px-3.5 py-2 text-xs font-semibold rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-700 dark:text-slate-200 hover:bg-slate-50 dark:hover:bg-slate-700 disabled:opacity-40 disabled:cursor-not-allowed"
            >
              {initing ? <Loader2 className="w-3.5 h-3.5 animate-spin text-indigo-600" /> : <Wrench className="w-3.5 h-3.5 text-indigo-600" />}
              {t('db.action.init')}
            </button>
          )}
        </div>

        <div className="flex items-center gap-2">
          {!isBuiltin && sink.source === 'config' && (
            <button
              type="button"
              disabled={deleting || !canAdmin}
              title={!canAdmin ? ROLE_MIN_HINT.admin : undefined}
              onClick={() => void handleDelete()}
              className="inline-flex items-center gap-1.5 px-3 py-2 text-xs font-semibold rounded-md border border-rose-200 dark:border-rose-800 bg-white dark:bg-slate-900 text-rose-600 dark:text-rose-400 hover:bg-rose-50 dark:hover:bg-rose-950/40 disabled:opacity-40 disabled:cursor-not-allowed"
            >
              {deleting ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Trash2 className="w-3.5 h-3.5" />}
              {t('db.action.delete')}
            </button>
          )}
          <button
            type="button"
            disabled={saving || !canAdmin}
            title={!canAdmin ? ROLE_MIN_HINT.admin : undefined}
            onClick={() => void handleSave()}
            className="inline-flex items-center gap-1.5 px-4 py-2 text-xs font-bold rounded-md bg-indigo-600 text-white hover:bg-indigo-700 shadow-sm disabled:opacity-40 disabled:cursor-not-allowed"
          >
            {saving ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Save className="w-3.5 h-3.5" />}
            {t('db.action.save')}
            {dirty && <span className="w-1.5 h-1.5 rounded-full bg-amber-300" />}
          </button>
        </div>
      </div>
    </div>
  );
}
