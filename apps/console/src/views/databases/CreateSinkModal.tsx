import React, { useEffect, useState } from 'react';
import { CheckCircle2, XCircle, Play, Loader2, Database } from 'lucide-react';
import {
  createDatabase, testDatabaseAdHoc,
  type DatabaseDriverDescriptor, type DatabaseRoutingPolicy, type DatabaseTestReport, type GatewayChannel,
} from '../../api';
import { Modal, Toggle } from '../../components/ui';
import { toast } from '../../components/Toast';
import { useI18n } from '../../i18n';

interface Props {
  open: boolean;
  drivers: DatabaseDriverDescriptor[];
  channels: GatewayChannel[];
  onClose: () => void;
  onCreated: (newId: string) => Promise<void>;
}

export default function CreateSinkModal({ open, drivers, channels, onClose, onCreated }: Props): React.JSX.Element {
  const { t, lang } = useI18n();
  const externalDrivers = drivers.filter((d) => d.kind !== 'sqlite');
  const firstAvailable = externalDrivers.find((d) => d.available);

  const [driverKind, setDriverKind] = useState(firstAvailable?.kind ?? 'tdengine');
  const [name, setName] = useState('');
  const [nameEdited, setNameEdited] = useState(false);
  const [sinkId, setSinkId] = useState('');
  const [enabled, setEnabled] = useState(true);
  const [params, setParams] = useState<Record<string, unknown>>({});
  const [routing, setRouting] = useState<DatabaseRoutingPolicy>({
    mode: 'all',
    channelIds: [],
    writeAlarms: true,
    isPrimaryReader: false,
  });
  const [testing, setTesting] = useState(false);
  const [saving, setSaving] = useState(false);
  const [testReport, setTestReport] = useState<DatabaseTestReport | null>(null);

  const activeDriver = externalDrivers.find((d) => d.kind === driverKind) ?? firstAvailable;

  useEffect(() => {
    if (!open) return;
    const target = externalDrivers.find((d) => d.available) ?? externalDrivers[0];
    if (target) {
      setDriverKind(target.kind);
      setParams({ ...(target.defaultParams ?? {}) });
      setName(`${target.displayName} ${lang === 'zh' ? '主库' : 'Primary'}`);
    }
    setNameEdited(false);
    setSinkId('');
    setEnabled(true);
    setRouting({ mode: 'all', channelIds: [], writeAlarms: true, isPrimaryReader: false });
    setTestReport(null);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  const selectEngine = (d: DatabaseDriverDescriptor): void => {
    if (!d.available) return;
    setDriverKind(d.kind);
    setParams({ ...(d.defaultParams ?? {}) });
    if (!nameEdited) {
      setName(`${d.displayName} ${lang === 'zh' ? '主库' : 'Primary'}`);
    }
    setTestReport(null);
  };

  const toggleChannel = (channelId: string): void => {
    setRouting((prev) => {
      const list = prev.channelIds ?? [];
      const next = list.includes(channelId) ? list.filter((c) => c !== channelId) : [...list, channelId];
      return { ...prev, channelIds: next };
    });
  };

  const handleTest = async (): Promise<void> => {
    setTesting(true);
    setTestReport(null);
    try {
      const res = await testDatabaseAdHoc({
        name: name || driverKind,
        driver: driverKind,
        enabled,
        params,
        routing,
      });
      setTestReport(res.report);
      if (res.ok) {
        toast(lang === 'zh' ? `预测试通过 (${res.report.latencyMs}ms)` : `Pre-test OK (${res.report.latencyMs}ms)`);
      } else {
        toast(res.report.error || (lang === 'zh' ? '连接测试失败' : 'Connection test failed'), false);
      }
    } catch (e) {
      toast(String((e as Error).message ?? e), false);
    } finally {
      setTesting(false);
    }
  };

  const handleCreate = async (): Promise<void> => {
    if (!name.trim()) {
      toast(lang === 'zh' ? '请填写数据源名称' : 'Please enter a display name', false);
      return;
    }
    setSaving(true);
    try {
      const created = await createDatabase({
        id: sinkId.trim() || undefined,
        name: name.trim(),
        driver: driverKind,
        enabled,
        params,
        routing,
      });
      toast(lang === 'zh' ? `数据源 "${created.name}" 已创建并热生效` : `Created "${created.name}"`);
      await onCreated(created.id);
      onClose();
    } catch (e) {
      toast(String((e as Error).message ?? e), false);
    } finally {
      setSaving(false);
    }
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={t('db.modal.title')}
      subtitle={lang === 'zh' ? '新增外部时序数据源，保存后无需重启网关即热生效。' : 'Add an external time-series sink; hot-reloads without restarting the gateway.'}
      maxWidthClass="max-w-2xl"
      footer={
        <div className="flex items-center justify-between w-full gap-3">
          <button
            type="button"
            disabled={testing || !activeDriver?.available}
            onClick={() => void handleTest()}
            className="inline-flex items-center gap-1.5 px-3.5 py-2 text-xs font-semibold rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-700 dark:text-slate-200 hover:bg-slate-50 dark:hover:bg-slate-700 disabled:opacity-40"
          >
            {testing ? <Loader2 className="w-3.5 h-3.5 animate-spin text-emerald-600" /> : <Play className="w-3.5 h-3.5 text-emerald-600" />}
            {t('db.modal.preTest')}
          </button>
          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={onClose}
              className="px-4 py-2 text-xs font-semibold rounded-md border border-slate-300 dark:border-slate-700 bg-white dark:bg-slate-800 text-slate-700 dark:text-slate-200 hover:bg-slate-50 dark:hover:bg-slate-700"
            >
              {t('common.cancel')}
            </button>
            <button
              type="button"
              disabled={saving || !activeDriver?.available}
              onClick={() => void handleCreate()}
              className="inline-flex items-center gap-1.5 px-4 py-2 text-xs font-bold rounded-md bg-indigo-600 text-white hover:bg-indigo-700 disabled:opacity-40"
            >
              {saving && <Loader2 className="w-3.5 h-3.5 animate-spin" />}
              {t('db.modal.create')}
            </button>
          </div>
        </div>
      }
    >
      <div className="space-y-5 max-h-[68vh] overflow-y-auto pr-1 fb-scroll-subtle">
        {/* 引擎卡片选择 */}
        <div>
          <label className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-2">{t('db.modal.pickEngine')}</label>
          <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
            {externalDrivers.map((d) => {
              const selected = d.kind === driverKind;
              return (
                <button
                  key={d.kind}
                  type="button"
                  disabled={!d.available}
                  onClick={() => selectEngine(d)}
                  className={`text-left p-3 rounded-lg border transition-all ${
                    !d.available
                      ? 'opacity-55 cursor-not-allowed bg-slate-50 dark:bg-slate-800/40 border-dashed border-slate-300 dark:border-slate-700'
                      : selected
                      ? 'border-indigo-500 bg-indigo-50/70 dark:bg-indigo-950/40 ring-2 ring-indigo-500/20'
                      : 'border-slate-200 dark:border-slate-700 bg-white dark:bg-slate-900 hover:border-slate-300 dark:hover:border-slate-600'
                  }`}
                >
                  <div className="flex items-center justify-between gap-1">
                    <span className="font-bold text-xs text-slate-800 dark:text-slate-100 flex items-center gap-1.5">
                      <Database className="w-3.5 h-3.5 text-indigo-500" />
                      {d.displayName}
                    </span>
                    {!d.available && (
                      <span className="px-1.5 py-0.5 rounded bg-slate-200 dark:bg-slate-700 text-[9px] font-bold text-slate-600 dark:text-slate-300">
                        {d.stageHint || 'Stage 2'}
                      </span>
                    )}
                  </div>
                  <p className="text-[11px] text-slate-500 dark:text-slate-400 mt-1 line-clamp-2">
                    {lang === 'zh' ? d.description : d.descriptionEn}
                  </p>
                </button>
              );
            })}
          </div>
        </div>

        {/* 名称与 ID */}
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5">
          <div>
            <label className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
              {t('db.field.name')} <span className="text-rose-500">*</span>
            </label>
            <input
              value={name}
              onChange={(e) => { setName(e.target.value); setNameEdited(true); }}
              className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 rounded-md text-sm bg-white dark:bg-slate-800 text-slate-900 dark:text-slate-100"
            />
          </div>
          <div>
            <label className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">{t('db.field.id')}</label>
            <input
              value={sinkId}
              placeholder="td_plant_01"
              onChange={(e) => setSinkId(e.target.value)}
              className="w-full px-3 py-2 border border-slate-300 dark:border-slate-700 rounded-md text-sm font-mono bg-white dark:bg-slate-800 text-slate-900 dark:text-slate-100"
            />
          </div>
        </div>

        {/* 动态连接参数 */}
        {activeDriver && (
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3.5">
            {activeDriver.fields.map((field) => (
              <div key={field.key} className={field.type === 'url' ? 'sm:col-span-2' : ''}>
                <label className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">
                  {lang === 'zh' ? field.label : field.labelEn}
                  {field.required && <span className="text-rose-500 ml-0.5">*</span>}
                </label>
                <input
                  type={field.type === 'password' ? 'password' : field.type === 'number' ? 'number' : 'text'}
                  value={String(params[field.key] ?? '')}
                  placeholder={field.placeholder}
                  onChange={(e) => setParams((prev) => ({ ...prev, [field.key]: field.type === 'number' ? Number(e.target.value) : e.target.value }))}
                  className={`w-full px-3 py-2 border border-slate-300 dark:border-slate-700 rounded-md text-sm bg-white dark:bg-slate-800 text-slate-900 dark:text-slate-100 ${
                    field.type === 'url' || field.type === 'number' ? 'font-mono' : ''
                  }`}
                />
                {(field.helpText || field.helpTextEn) && (
                  <p className="text-[11px] text-slate-400 dark:text-slate-500 mt-1">
                    {lang === 'zh' ? field.helpText : (field.helpTextEn || field.helpText)}
                  </p>
                )}
              </div>
            ))}
          </div>
        )}

        {/* 路由与开关 */}
        <div className="pt-3 border-t border-slate-100 dark:border-slate-800 space-y-3">
          <div>
            <label className="block text-xs font-semibold text-slate-600 dark:text-slate-300 mb-1.5">{t('db.routing.mode')}</label>
            <select
              value={routing.mode}
              onChange={(e) => setRouting((prev) => ({ ...prev, mode: e.target.value as DatabaseRoutingPolicy['mode'] }))}
              className="w-full sm:w-72 px-3 py-2 border border-slate-300 dark:border-slate-700 rounded-md text-sm bg-white dark:bg-slate-800 text-slate-900 dark:text-slate-100"
            >
              <option value="all">{t('db.routing.mode.all')}</option>
              <option value="channels">{t('db.routing.mode.channels')}</option>
              <option value="rules_only">{t('db.routing.mode.rules_only')}</option>
              <option value="disabled">{t('db.routing.mode.disabled')}</option>
            </select>
          </div>
          {routing.mode === 'channels' && (
            <div className="p-3 rounded-lg bg-slate-50 dark:bg-slate-800/50 border border-slate-200 dark:border-slate-700">
              <div className="text-[11px] font-semibold text-slate-600 dark:text-slate-300 mb-2">{t('db.routing.channelsLabel')}</div>
              {channels.length === 0 ? (
                <div className="text-xs text-slate-400">{t('db.routing.noChannels')}</div>
              ) : (
                <div className="grid grid-cols-1 sm:grid-cols-2 gap-1.5">
                  {channels.map((ch) => {
                    const checked = (routing.channelIds ?? []).includes(ch.id);
                    return (
                      <label
                        key={ch.id}
                        className={`flex items-center gap-2 px-2 py-1 rounded border text-xs cursor-pointer ${
                          checked
                            ? 'bg-indigo-50 dark:bg-indigo-950/50 border-indigo-300 dark:border-indigo-700 text-indigo-800 dark:text-indigo-200'
                            : 'bg-white dark:bg-slate-900 border-slate-200 dark:border-slate-700 text-slate-600 dark:text-slate-300'
                        }`}
                      >
                        <input
                          type="checkbox"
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
          <div className="flex flex-wrap items-center gap-5">
            <div className="flex items-center gap-2">
              <Toggle checked={enabled} onChange={setEnabled} label={t('db.field.enabled')} />
              <span className="text-xs font-medium text-slate-700 dark:text-slate-200">{t('db.field.enabled')}</span>
            </div>
            <div className="flex items-center gap-2">
              <Toggle checked={routing.writeAlarms} onChange={(v) => setRouting((p) => ({ ...p, writeAlarms: v }))} label={t('db.routing.writeAlarms')} />
              <span className="text-xs font-medium text-slate-700 dark:text-slate-200">{t('db.routing.writeAlarms')}</span>
            </div>
            <div className="flex items-center gap-2">
              <Toggle checked={routing.isPrimaryReader} onChange={(v) => setRouting((p) => ({ ...p, isPrimaryReader: v }))} label={t('db.routing.primaryReader')} />
              <span className="text-xs font-medium text-slate-700 dark:text-slate-200">{t('db.routing.primaryReader')}</span>
            </div>
          </div>
        </div>

        {/* 预测试报告 */}
        {testReport && (
          <div
            className={`p-3 rounded-lg border text-xs space-y-1.5 ${
              testReport.ok
                ? 'bg-emerald-50 dark:bg-emerald-950/30 border-emerald-200 dark:border-emerald-800 text-emerald-800 dark:text-emerald-200'
                : 'bg-rose-50 dark:bg-rose-950/30 border-rose-200 dark:border-rose-800 text-rose-800 dark:text-rose-200'
            }`}
          >
            <div className="flex items-center justify-between font-semibold">
              <span className="flex items-center gap-1.5">
                {testReport.ok ? <CheckCircle2 className="w-4 h-4" /> : <XCircle className="w-4 h-4" />}
                {testReport.ok ? (lang === 'zh' ? '预测试连通成功' : 'Pre-test succeeded') : testReport.error}
              </span>
              <span className="font-mono">{testReport.latencyMs}ms</span>
            </div>
            {testReport.steps.map((s) => (
              <div key={s.name} className="flex items-center justify-between text-[11px] opacity-90">
                <span>{s.ok ? '✓' : '✕'} {s.label}: {s.detail}</span>
                <span className="font-mono">{s.latencyMs}ms</span>
              </div>
            ))}
          </div>
        )}
      </div>
    </Modal>
  );
}
